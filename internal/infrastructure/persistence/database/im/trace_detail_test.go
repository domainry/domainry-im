package im_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/domainry/domainry-foundation/entityid"
	"github.com/domainry/domainry-im/internal/domain/conversation/model"
	imstore "github.com/domainry/domainry-im/internal/infrastructure/persistence/database/im"
	"github.com/domainry/domainry-im/internal/monitoringmodel"
	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func TestIMMessageTraceAndDetailUseCommittedIdentityWithoutPrivateContent(t *testing.T) {
	store := openStore(t)
	recorder := imMessageTraceRecorder(t)
	traceID, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	spanID, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	parent := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: trace.FlagsSampled}))

	actor := model.Actor{WorkspaceID: "workspace-private-123", SubjectID: "subject-private-123", DisplayName: "Private Actor"}
	createdAt := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	thread, err := store.CreateThread(parent, actor, model.Thread{ID: "thread-private-123", Kind: model.ThreadGroup, ClientThreadID: "client-thread-private-123", MemberIDs: []string{actor.SubjectID}, CreatedAt: createdAt, UpdatedAt: createdAt})
	if err != nil {
		t.Fatal(err)
	}
	executionID, err := entityid.New("immsg")
	if err != nil {
		t.Fatal(err)
	}
	message := model.Message{
		ID: executionID, ClientMessageID: "client-message-private-123", SenderID: actor.SubjectID, SenderName: actor.DisplayName,
		Kind: model.MessageStructured, ContentType: "application/vnd.private.customer+json", Data: json.RawMessage(`{"customer_secret":"private-payload-123"}`),
		Tags: []string{"private-tag-123"}, Attachments: []model.Attachment{{ID: "attachment-private-123", FileID: "file-private-123", ContentType: "image/png", SizeBytes: 7}}, CreatedAt: createdAt,
	}
	first, inserted, err := store.AppendMessage(parent, actor, thread.ID, message)
	if err != nil || !inserted || first.ID != executionID {
		t.Fatalf("first=%+v inserted=%v err=%v", first, inserted, err)
	}
	replayCandidate, err := entityid.New("immsg")
	if err != nil {
		t.Fatal(err)
	}
	replay := message
	replay.ID = replayCandidate
	second, inserted, err := store.AppendMessage(parent, actor, thread.ID, replay)
	if err != nil || inserted || second.ID != executionID {
		t.Fatalf("replay=%+v inserted=%v err=%v", second, inserted, err)
	}

	spans := imMessageTraceSpans(recorder)
	if len(spans) != 2 || spans[0].SpanKind() != trace.SpanKindInternal || spans[0].Parent().TraceID() != traceID || spans[0].Parent().SpanID() != spanID {
		t.Fatalf("message spans=%+v", spans)
	}
	firstAttributes := imMessageTraceAttributes(spans[0].Attributes())
	secondAttributes := imMessageTraceAttributes(spans[1].Attributes())
	if firstAttributes["domainry.execution_id"] != executionID || firstAttributes["domainry.content.reference"] != monitoringmodel.IMMessageContentReference(executionID) || firstAttributes["domainry.outcome"] != "committed" {
		t.Fatalf("first span attributes=%v", firstAttributes)
	}
	if secondAttributes["domainry.execution_id"] != executionID || secondAttributes["domainry.outcome"] != "replayed" {
		t.Fatalf("replay span did not bind committed identity: %v", secondAttributes)
	}
	for _, forbidden := range []string{actor.WorkspaceID, actor.SubjectID, actor.DisplayName, thread.ID, message.ClientMessageID, replayCandidate, message.ContentType, "private-payload-123", "private-tag-123", "attachment-private-123", "file-private-123"} {
		for _, attributes := range []map[string]string{firstAttributes, secondAttributes} {
			for key, value := range attributes {
				if strings.Contains(key, forbidden) || strings.Contains(value, forbidden) {
					t.Fatalf("private value %q escaped into span: %v", forbidden, attributes)
				}
			}
		}
	}

	request := monitoringcontract.TraceDetailRequest{
		ContractVersion: monitoringcontract.TraceDetailContractVersion, Owner: "im",
		OwnerExecutionID: executionID, ContentReference: monitoringmodel.IMMessageContentReference(executionID),
		SpanKind: monitoringmodel.IMMessageSpanKind, OperationKey: monitoringmodel.IMMessageAppendOperation,
	}
	principal := monitoringcontract.TraceDetailPrincipal{WorkspaceID: actor.WorkspaceID, SubjectID: "operator-private-123", RequestID: strings.Repeat("1", 32)}
	detail, err := store.IMTraceDetail(t.Context(), request, principal)
	if err != nil || detail.ValidateFor(request) != nil {
		t.Fatalf("detail=%+v err=%v", detail, err)
	}
	encoded, _ := json.Marshal(detail)
	text := string(encoded)
	for _, required := range []string{`"kind":"structured"`, `"status":"committed"`, `"tag_count":1`, `"attachment_count":1`, `"created_at":"2026-11-30T12:00:00Z"`} {
		if !strings.Contains(text, required) {
			t.Fatalf("authorized evidence %q missing: %s", required, text)
		}
	}
	for _, forbidden := range []string{actor.WorkspaceID, actor.SubjectID, principal.SubjectID, thread.ID, message.ClientMessageID, message.ContentType, "private-payload-123", "private-tag-123", "attachment-private-123", "file-private-123"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("private value %q escaped into detail: %s", forbidden, text)
		}
	}

	request.ContentReference = monitoringmodel.IMMessageContentReference(replayCandidate)
	if _, err = store.IMTraceDetail(t.Context(), request, principal); monitoringcontract.TraceDetailErrorCodeOf(err) != monitoringcontract.TraceDetailErrorNotFound {
		t.Fatalf("forged reference err=%v", err)
	}
	request.ContentReference = monitoringmodel.IMMessageContentReference(executionID)
	principal.WorkspaceID = "another-workspace"
	if _, err = store.IMTraceDetail(t.Context(), request, principal); monitoringcontract.TraceDetailErrorCodeOf(err) != monitoringcontract.TraceDetailErrorNotFound {
		t.Fatalf("cross-workspace detail err=%v", err)
	}
}

func TestIMMessageRollbackDoesNotExposeCandidateSelector(t *testing.T) {
	store := openStore(t)
	recorder := imMessageTraceRecorder(t)
	member := model.Actor{WorkspaceID: "workspace-rollback", SubjectID: "member"}
	outsider := model.Actor{WorkspaceID: member.WorkspaceID, SubjectID: "outsider-private"}
	now := time.Now().UTC()
	thread, err := store.CreateThread(t.Context(), member, model.Thread{ID: "thread-rollback", Kind: model.ThreadGroup, ClientThreadID: "thread-rollback", MemberIDs: []string{member.SubjectID}, CreatedAt: now, UpdatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	candidate, err := entityid.New("immsg")
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = store.AppendMessage(t.Context(), outsider, thread.ID, model.Message{ID: candidate, ClientMessageID: "rollback-private", SenderID: outsider.SubjectID, Kind: model.MessageText, Text: "rollback-content-private", CreatedAt: now})
	if err == nil {
		t.Fatal("outsider append succeeded")
	}
	spans := imMessageTraceSpans(recorder)
	if len(spans) != 1 {
		t.Fatalf("rollback spans=%+v", spans)
	}
	attributes := imMessageTraceAttributes(spans[0].Attributes())
	if attributes["domainry.outcome"] != "error" || attributes["domainry.execution_id"] != "" || attributes["domainry.content.reference"] != "" {
		t.Fatalf("rollback exposed candidate selector: %v", attributes)
	}
	for _, value := range attributes {
		if strings.Contains(value, candidate) || strings.Contains(value, outsider.SubjectID) || strings.Contains(value, "rollback-content-private") {
			t.Fatalf("rollback private content escaped into span: %v", attributes)
		}
	}
	request := monitoringcontract.TraceDetailRequest{
		ContractVersion: monitoringcontract.TraceDetailContractVersion, Owner: "im", OwnerExecutionID: candidate,
		ContentReference: monitoringmodel.IMMessageContentReference(candidate), SpanKind: monitoringmodel.IMMessageSpanKind, OperationKey: monitoringmodel.IMMessageAppendOperation,
	}
	principal := monitoringcontract.TraceDetailPrincipal{WorkspaceID: member.WorkspaceID, SubjectID: "operator", RequestID: strings.Repeat("2", 32)}
	if _, err = store.IMTraceDetail(t.Context(), request, principal); monitoringcontract.TraceDetailErrorCodeOf(err) != monitoringcontract.TraceDetailErrorNotFound {
		t.Fatalf("rollback detail err=%v", err)
	}
}

func imMessageTraceRecorder(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	previous := otel.GetTracerProvider()
	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		_ = provider.Shutdown(t.Context())
		otel.SetTracerProvider(previous)
	})
	return recorder
}

func imMessageTraceSpans(recorder *tracetest.SpanRecorder) []sdktrace.ReadOnlySpan {
	spans := make([]sdktrace.ReadOnlySpan, 0)
	for _, span := range recorder.Ended() {
		if span.Name() == monitoringmodel.IMMessageAppendOperation {
			spans = append(spans, span)
		}
	}
	return spans
}

func imMessageTraceAttributes(attributes []attribute.KeyValue) map[string]string {
	values := make(map[string]string, len(attributes))
	for _, item := range attributes {
		values[string(item.Key)] = item.Value.Emit()
	}
	return values
}

var _ interface {
	IMTraceDetail(context.Context, monitoringcontract.TraceDetailRequest, monitoringcontract.TraceDetailPrincipal) (monitoringcontract.TraceDetail, error)
} = (*imstore.Store)(nil)
