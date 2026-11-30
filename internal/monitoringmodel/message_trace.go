package monitoringmodel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"

	"github.com/domainry/domainry-foundation/entityid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	IMMessageAppendOperation = "im.message.append"
	IMMessageSpanKind        = "im"
)

var imTraceErrorCodePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func ValidateIMMessageExecutionID(executionID string) error {
	return entityid.Validate("immsg", strings.TrimSpace(executionID))
}

func IMMessageContentReference(executionID string) string {
	digest := sha256.Sum256([]byte(strings.TrimSpace(executionID)))
	return "im_message:" + hex.EncodeToString(digest[:])
}

// StartIMMessageSpan starts before the persistence transaction so database
// work remains inside the inherited request trace. The durable selector is
// deliberately bound only after the transaction commits or an idempotent
// replay returns the already committed message identity.
func StartIMMessageSpan(ctx context.Context) (context.Context, trace.Span) {
	return otel.Tracer("github.com/domainry/domainry-im/message").Start(ctx, IMMessageAppendOperation,
		trace.WithSpanKind(trace.SpanKindInternal),
		trace.WithAttributes(
			attribute.String("domainry.owner", "im"),
			attribute.String("domainry.module", "im"),
			attribute.String("domainry.operation.key", IMMessageAppendOperation),
			attribute.String("domainry.operation.kind", "message"),
			attribute.String("domainry.span.kind", IMMessageSpanKind),
		),
	)
}

func BindIMMessageSpan(span trace.Span, executionID string) {
	executionID = strings.TrimSpace(executionID)
	if span == nil || ValidateIMMessageExecutionID(executionID) != nil {
		return
	}
	span.SetAttributes(
		attribute.String("domainry.execution_id", executionID),
		attribute.String("domainry.content.reference", IMMessageContentReference(executionID)),
	)
}

func FinishIMMessageSpan(span trace.Span, outcome string, err error) {
	if span == nil {
		return
	}
	outcome = strings.TrimSpace(outcome)
	if outcome == "" {
		outcome = "committed"
	}
	if err != nil {
		code := IMTraceErrorCode(err)
		outcome = "error"
		span.SetStatus(codes.Error, code)
		span.SetAttributes(
			attribute.String("domainry.error.code", code),
			attribute.String("domainry.error.kind", "message_persistence"),
		)
	}
	span.SetAttributes(attribute.String("domainry.outcome", outcome))
	span.End()
}

func IMTraceErrorCode(err error) string {
	const fallback = "im.message_append_failed"
	if err == nil {
		return fallback
	}
	var coded interface{ ErrorCode() string }
	if errors.As(err, &coded) {
		candidate := strings.TrimSpace(coded.ErrorCode())
		if imTraceErrorCodePattern.MatchString(candidate) {
			return candidate
		}
	}
	return fallback
}
