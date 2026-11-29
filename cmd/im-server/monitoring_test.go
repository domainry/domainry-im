package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	monitoringsdk "github.com/domainry/domainry-monitoring-sdk"
	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
	monitoringtargethttp "github.com/domainry/domainry-monitoring-sdk/targethttp"
)

type routeMonitoringProvider struct {
	descriptor monitoringcontract.OwnerDescriptor
}

func (provider routeMonitoringProvider) Descriptor() monitoringcontract.OwnerDescriptor {
	return provider.descriptor
}

func (provider routeMonitoringProvider) Observe(context.Context) (monitoringcontract.OwnerObservation, error) {
	now := time.Now().UTC()
	return monitoringcontract.OwnerObservation{Descriptor: provider.descriptor, ObservedAt: now, Status: monitoringcontract.OwnerStatusHealthy}.Normalize(), nil
}

func TestIMHTTPHandlerProtectsMonitoringSnapshotOnPublicListener(t *testing.T) {
	provider := routeMonitoringProvider{descriptor: monitoringcontract.SealOwnerDescriptor(monitoringcontract.OwnerDescriptor{
		Owner: "im", Module: "im", Service: "domainry-im", Topology: "saas", FreshnessSeconds: 30,
	})}
	host := standaloneMonitoringHost{identity: monitoringcontract.Identity{ServiceName: "domainry-im", ServiceVersion: "test"}, provider: provider}
	target, err := monitoringtargethttp.New(monitoringtargethttp.Config{
		Application: monitoringsdk.ApplicationRef{RuntimeID: "im-test"}, Host: host, Token: "operations-secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	public := http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) { response.WriteHeader(http.StatusTeapot) })
	handler := imHTTPHandler(public, target.Routes(), nil)

	unauthorized := httptest.NewRecorder()
	handler.ServeHTTP(unauthorized, httptest.NewRequest(http.MethodGet, monitoringsdk.InternalSnapshotPath, nil))
	if unauthorized.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized monitoring status=%d body=%s", unauthorized.Code, unauthorized.Body.String())
	}

	authorized := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, monitoringsdk.InternalSnapshotPath, nil)
	request.Header.Set("Authorization", "Bearer operations-secret")
	handler.ServeHTTP(authorized, request)
	if authorized.Code != http.StatusOK || !strings.Contains(authorized.Body.String(), `"owner":"im"`) {
		t.Fatalf("authorized monitoring status=%d body=%s", authorized.Code, authorized.Body.String())
	}

	publicResponse := httptest.NewRecorder()
	handler.ServeHTTP(publicResponse, httptest.NewRequest(http.MethodGet, "/live", nil))
	if publicResponse.Code != http.StatusTeapot {
		t.Fatalf("public route was captured by operations handler: %d", publicResponse.Code)
	}
}
