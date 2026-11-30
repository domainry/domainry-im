package im

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/domainry/domainry-im/internal/domain/conversation/model"
	"github.com/domainry/domainry-im/internal/monitoringmodel"
	monitoringcontract "github.com/domainry/domainry-monitoring-sdk/contract"
	"github.com/domainry/domainry-orm/query"
)

type imMessageTraceRecord struct {
	Kind            model.MessageKind
	CreatedAt       int64
	TagCount        int64
	AttachmentCount int64
}

func (s *Store) IMTraceDetail(ctx context.Context, request monitoringcontract.TraceDetailRequest, principal monitoringcontract.TraceDetailPrincipal) (monitoringcontract.TraceDetail, error) {
	if s == nil || s.database == nil {
		return monitoringcontract.TraceDetail{}, imTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, nil)
	}
	if err := request.Validate(); err != nil || request.Owner != "im" || request.SpanKind != monitoringmodel.IMMessageSpanKind || request.OperationKey != monitoringmodel.IMMessageAppendOperation || request.Attempt != nil || request.Step != nil {
		return monitoringcontract.TraceDetail{}, imTraceDetailError(monitoringcontract.TraceDetailErrorInvalid, err)
	}
	if monitoringmodel.ValidateIMMessageExecutionID(request.OwnerExecutionID) != nil {
		return monitoringcontract.TraceDetail{}, imTraceDetailError(monitoringcontract.TraceDetailErrorInvalid, nil)
	}
	if err := principal.Validate(); err != nil {
		return monitoringcontract.TraceDetail{}, imTraceDetailError(monitoringcontract.TraceDetailErrorDenied, err)
	}
	if request.ContentReference != monitoringmodel.IMMessageContentReference(request.OwnerExecutionID) {
		return monitoringcontract.TraceDetail{}, imTraceDetailError(monitoringcontract.TraceDetailErrorNotFound, nil)
	}
	record, err := s.imMessageTraceRecord(ctx, principal.WorkspaceID, request.OwnerExecutionID)
	if err == sql.ErrNoRows {
		return monitoringcontract.TraceDetail{}, imTraceDetailError(monitoringcontract.TraceDetailErrorNotFound, nil)
	}
	if err != nil {
		return monitoringcontract.TraceDetail{}, imTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	if record.CreatedAt <= 0 || !validMessageKind(record.Kind) {
		return monitoringcontract.TraceDetail{}, imTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, nil)
	}
	message, err := imTraceDetailSection("message", "Message", map[string]any{
		"kind": record.Kind,
	})
	if err != nil {
		return monitoringcontract.TraceDetail{}, imTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	state, err := imTraceDetailSection("durable_state", "Durable state", map[string]any{
		"status": "committed", "tag_count": record.TagCount, "attachment_count": record.AttachmentCount,
	})
	if err != nil {
		return monitoringcontract.TraceDetail{}, imTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	timing, err := imTraceDetailSection("timing", "Timing", map[string]any{
		"created_at": time.UnixMilli(record.CreatedAt).UTC(),
	})
	if err != nil {
		return monitoringcontract.TraceDetail{}, imTraceDetailError(monitoringcontract.TraceDetailErrorUnavailable, err)
	}
	return monitoringcontract.TraceDetail{
		ContractVersion: monitoringcontract.TraceDetailContractVersion,
		Owner:           request.Owner, OwnerExecutionID: request.OwnerExecutionID, ContentReference: request.ContentReference,
		SpanKind: request.SpanKind, Title: "IM message persistence",
		Sections: []monitoringcontract.TraceDetailSection{message, state, timing},
		Redacted: true, RetrievedAt: time.Now().UTC(),
	}, nil
}

func (s *Store) imMessageTraceRecord(ctx context.Context, workspaceID, messageID string) (imMessageTraceRecord, error) {
	statement, arguments, err := query.NewSelectBuilder(s.dialect, messagesTable).
		Columns("payload_json", "created_at_ms").
		Where(query.And(query.Equal("workspace_id", workspaceID), query.Equal("message_id", messageID))).
		Limit(1).
		Build()
	if err != nil {
		return imMessageTraceRecord{}, err
	}
	var payload []byte
	var record imMessageTraceRecord
	if err := s.database.QueryRowContext(ctx, statement, arguments...).Scan(&payload, &record.CreatedAt); err != nil {
		return imMessageTraceRecord{}, err
	}
	var message struct {
		Kind model.MessageKind `json:"kind"`
	}
	if err := json.Unmarshal(payload, &message); err != nil {
		return imMessageTraceRecord{}, err
	}
	record.Kind = message.Kind
	if record.TagCount, err = s.imMessageTraceCount(ctx, messageTagsTable, workspaceID, messageID); err != nil {
		return imMessageTraceRecord{}, err
	}
	if record.AttachmentCount, err = s.imMessageTraceCount(ctx, attachmentsTable, workspaceID, messageID); err != nil {
		return imMessageTraceRecord{}, err
	}
	return record, nil
}

func (s *Store) imMessageTraceCount(ctx context.Context, table, workspaceID, messageID string) (int64, error) {
	statement, arguments, err := query.NewSelectBuilder(s.dialect, table).
		Projections(query.Project(query.CountAll())).
		Where(query.And(query.Equal("workspace_id", workspaceID), query.Equal("message_id", messageID))).
		Build()
	if err != nil {
		return 0, err
	}
	var count int64
	err = s.database.QueryRowContext(ctx, statement, arguments...).Scan(&count)
	return count, err
}

func validMessageKind(kind model.MessageKind) bool {
	switch kind {
	case model.MessageText, model.MessageAttachment, model.MessageTemplate, model.MessageStructured:
		return true
	default:
		return false
	}
}

func imTraceDetailSection(key, label string, value any) (monitoringcontract.TraceDetailSection, error) {
	payload, err := json.Marshal(value)
	if err != nil {
		return monitoringcontract.TraceDetailSection{}, err
	}
	originalBytes, truncated := int64(len(payload)), false
	if len(payload) > monitoringcontract.TraceDetailMaxSectionBytes {
		digest := sha256.Sum256(payload)
		payload, err = json.Marshal(map[string]any{"truncated": true, "original_bytes": originalBytes, "content_sha256": hex.EncodeToString(digest[:])})
		if err != nil {
			return monitoringcontract.TraceDetailSection{}, err
		}
		truncated = true
	}
	digest := sha256.Sum256(payload)
	return monitoringcontract.TraceDetailSection{
		Key: key, Label: label, MediaType: monitoringcontract.TraceDetailMediaTypeJSON, Content: payload,
		PayloadSHA256: hex.EncodeToString(digest[:]), OriginalBytes: originalBytes, Truncated: truncated,
		RedactionLabels: []string{"workspace_identity", "subject_identity", "thread_identity", "message_identity", "idempotency_identity", "message_content", "content_contract", "tag_identity", "attachment_identity", "file_identity"},
	}, nil
}

func imTraceDetailError(code monitoringcontract.TraceDetailErrorCode, err error) error {
	return monitoringcontract.NewTraceDetailError(code, err)
}
