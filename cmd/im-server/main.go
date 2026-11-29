package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/domainry/domainry-foundation/logging"
	"github.com/domainry/domainry-foundation/processhost"
	"github.com/domainry/domainry-im/internal/assembly/saas"
	"github.com/domainry/domainry-im/internal/infrastructure/config"
	monitoringsdk "github.com/domainry/domainry-monitoring-sdk"
	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
	monitoringmodulehost "github.com/domainry/domainry-monitoring-sdk/modulehost"
	monitoringopenmetrics "github.com/domainry/domainry-monitoring-sdk/openmetrics"
	monitoringtargethttp "github.com/domainry/domainry-monitoring-sdk/targethttp"
)

func main() {
	if run() != nil {
		os.Exit(1)
	}
}

func run() (runErr error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	settings, err := config.FromEnvironment()
	if err != nil {
		return err
	}
	observability, err := processhost.Open(ctx, processhost.Config{ServiceName: "domainry-im", ServiceVersion: settings.ServiceVersion})
	if err != nil {
		return err
	}
	started := false
	startupFailure := logging.Failure{Stage: "configuration_load"}
	defer func() {
		if !started && runErr != nil {
			observability.StartFailed(context.Background(), runErr, startupFailure)
			runErr = errors.Join(runErr, observability.Close(context.Background(), nil))
			return
		}
		runErr = observability.Finish(context.Background(), nil, runErr)
	}()
	startupFailure = logging.Failure{Stage: "module_assembly"}
	service, err := saas.Open(ctx, settings)
	if err != nil {
		return err
	}
	defer service.Close(context.Background())
	monitoringProvider := service.MonitoringProvider()
	if monitoringProvider == nil {
		return fmt.Errorf("IM standalone monitoring provider is required")
	}
	monitoringHost := standaloneMonitoringHost{
		identity: monitoringcontract.Identity{ServiceName: "domainry-im", ServiceVersion: settings.ServiceVersion},
		provider: monitoringProvider,
	}
	if err := observability.RegisterMetricsProvider(processhost.MetricsProviderFunc(func(metricsCtx context.Context, writer io.Writer) error {
		return monitoringopenmetrics.WriteHost(metricsCtx, writer, settings.RuntimeID, monitoringHost)
	})); err != nil {
		return err
	}
	monitoringTarget, err := monitoringtargethttp.New(monitoringtargethttp.Config{
		Application: monitoringsdk.ApplicationRef{RuntimeID: settings.RuntimeID}, Host: monitoringHost, Token: strings.TrimSpace(settings.OperationsAccessToken),
	})
	if err != nil {
		return err
	}
	server := &http.Server{Addr: settings.ListenAddress, Handler: imHTTPHandler(service.Handler(), monitoringTarget.Routes(), observability), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second}
	startupFailure = logging.Failure{Stage: "listener_bind", Dependency: "public_listener"}
	listener, err := net.Listen("tcp", settings.ListenAddress)
	if err != nil {
		return err
	}
	result := make(chan error, 1)
	go func() { result <- server.Serve(listener) }()
	started = true
	observability.Started(ctx, map[string]any{"listener_group": "public"})
	select {
	case err := <-result:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		observability.Stopping(context.Background(), map[string]any{"reason": "signal"})
		shutdownContext, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return server.Shutdown(shutdownContext)
	}
}

type standaloneMonitoringHost struct {
	identity monitoringcontract.Identity
	provider monitoringmodulehost.Provider
}

func (host standaloneMonitoringHost) Identity() monitoringcontract.Identity { return host.identity }

func (host standaloneMonitoringHost) Providers() []monitoringmodulehost.Provider {
	return []monitoringmodulehost.Provider{host.provider}
}

func imHTTPHandler(public, operations http.Handler, observability *processhost.Host) http.Handler {
	if public == nil {
		public = http.NotFoundHandler()
	}
	if operations == nil {
		operations = http.NotFoundHandler()
	}
	if observability != nil {
		public = observability.Handler("public", public)
		operations = observability.Handler("ops", operations)
	}
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/metrics", monitoringsdk.InternalDescriptorPath, monitoringsdk.InternalSnapshotPath:
			operations.ServeHTTP(response, request)
		default:
			public.ServeHTTP(response, request)
		}
	})
}
