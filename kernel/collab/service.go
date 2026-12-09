// Package collab implements K11 generic multi-entity collaboration:
// threaded comments with @mentions, file attachments, activity feeds,
// transactional audit/outbox recording, and realtime SSE broadcasting.
package collab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	collabv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/collab/v1"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/outbox"
	"github.com/Setiawan-22/yggdrasil/kernel/realtime"
	"github.com/Setiawan-22/yggdrasil/kernel/storage"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	// Activity types matching core.entity_activities CHECK constraint.
	ActivityCreated    = "created"
	ActivityUpdated    = "updated"
	ActivityTransition = "transition"
	ActivityComment    = "comment"
	ActivityAttachment = "attachment"

	// Outbox & SSE event types.
	EventCommentAdded    = "collab.comment.added"
	EventAttachmentAdded = "collab.attachment.added"

	defaultListLimit = int32(50)
)

var mentionPattern = regexp.MustCompile(`@([a-zA-Z0-9._-]+)`)

// ServiceConfig configures generic entity collaboration services.
type ServiceConfig struct {
	TxManager *txmanager.TxManager
	Hub       *realtime.Hub
	Cedar     *iam.CedarEngine
	Logger    *slog.Logger
}

// Service manages generic comments, attachments, and activity feeds bound by
// (tenant_id, entity_type, entity_id).
type Service struct {
	txManager *txmanager.TxManager
	hub       *realtime.Hub
	cedar     *iam.CedarEngine
	logger    *slog.Logger
}

// NewService validates cfg and initializes a collab Service.
func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.TxManager == nil {
		return nil, errors.New("collab: txmanager is required")
	}
	cedarEng := cfg.Cedar
	if cedarEng == nil {
		var err error
		cedarEng, err = iam.NewCedarEngine(iam.DefaultCorePolicies(), iam.WithCoreSchema())
		if err != nil {
			return nil, fmt.Errorf("collab: initialize default cedar engine: %w", err)
		}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return &Service{
		txManager: cfg.TxManager,
		hub:       cfg.Hub,
		cedar:     cedarEng,
		logger:    logger,
	}, nil
}

// AddCommentInput holds validated fields for creating a comment or threaded reply.
type AddCommentInput struct {
	EntityType         string
	EntityID           uuid.UUID
	ParentCommentID    uuid.UUID
	AuthorMembershipID uuid.UUID
	Body               string
	IsInternal         bool
}

// AddComment persists a threaded comment, writes an activity timeline entry,
// emits an outbox event, and publishes an SSE event inside one transaction.
func (s *Service) AddComment(ctx context.Context, tc txmanager.TxContext, in AddCommentInput) (db.CoreEntityComment, error) {
	if s == nil || s.txManager == nil {
		return db.CoreEntityComment{}, errors.New("collab: service is not initialized")
	}
	et := strings.TrimSpace(in.EntityType)
	body := strings.TrimSpace(in.Body)
	if et == "" {
		return db.CoreEntityComment{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "entity_type", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}
	if in.EntityID == uuid.Nil {
		return db.CoreEntityComment{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "entity_id", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}
	if body == "" {
		return db.CoreEntityComment{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "body", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}

	commentID, err := uuid.NewV7()
	if err != nil {
		return db.CoreEntityComment{}, err
	}
	mentions := ExtractMentions(body)
	actorNull := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}

	var created db.CoreEntityComment
	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		authorMemID := in.AuthorMembershipID
		if authorMemID == uuid.Nil && tc.UserID != uuid.Nil {
			mem, mErr := q.GetTenantMembershipByUserID(ctx, tc.UserID)
			if mErr != nil {
				if errors.Is(mErr, pgx.ErrNoRows) {
					return errcontract.PermissionDenied("err.collab.membership_required")
				}
				return mErr
			}
			authorMemID = mem.ID
		}
		if authorMemID == uuid.Nil {
			return errcontract.PermissionDenied("err.collab.membership_required")
		}

		var parentNull uuid.NullUUID
		if in.ParentCommentID != uuid.Nil {
			parent, pErr := q.GetEntityCommentByID(ctx, in.ParentCommentID)
			if pErr != nil {
				if errors.Is(pErr, pgx.ErrNoRows) {
					return errcontract.NotFound("err.collab.parent_comment_not_found")
				}
				return pErr
			}
			if !strings.EqualFold(parent.EntityType, et) || parent.EntityID != in.EntityID {
				return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
					Field: "parent_comment_id", Code: "ENTITY_MISMATCH", I18NKey: "err.validation.failed",
				})
			}
			parentNull = uuid.NullUUID{UUID: parent.ID, Valid: true}
		}

		var qErr error
		created, qErr = q.CreateEntityComment(ctx, db.CreateEntityCommentParams{
			ID:                 commentID,
			TenantID:           tc.TenantID,
			EntityType:         et,
			EntityID:           in.EntityID,
			ParentCommentID:    parentNull,
			AuthorMembershipID: authorMemID,
			Body:               body,
			IsInternal:         in.IsInternal,
			CreatedBy:          actorNull,
			UpdatedBy:          actorNull,
		})
		if qErr != nil {
			return qErr
		}

		metaPayload, _ := json.Marshal(map[string]any{
			"comment_id":        created.ID.String(),
			"parent_comment_id": uuidOrEmpty(in.ParentCommentID),
			"is_internal":       created.IsInternal,
			"mentions":          mentions,
		})

		if _, aErr := RecordActivityTx(ctx, tx, tc, ActivityInput{
			EntityType:        et,
			EntityID:          in.EntityID,
			ActorMembershipID: uuid.NullUUID{UUID: authorMemID, Valid: true},
			ActivityType:      ActivityComment,
			Summary:           summarizeBody(body),
			MetadataJSON:      metaPayload,
		}); aErr != nil {
			return aErr
		}

		eventPayload, _ := json.Marshal(map[string]any{
			"comment_id":  created.ID.String(),
			"entity_type": et,
			"entity_id":   in.EntityID.String(),
			"is_internal": created.IsInternal,
			"mentions":    mentions,
		})
		if _, oErr := outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       tc.TenantID,
			Topic:          EventCommentAdded,
			IdempotencyKey: fmt.Sprintf("collab.comment:%s", created.ID),
			Payload:        eventPayload,
			TraceID:        tc.TraceID,
		}); oErr != nil {
			return oErr
		}
		if s.hub != nil {
			if hErr := s.hub.PublishTx(ctx, tx, realtime.Event{
				Type:      EventCommentAdded,
				TenantID:  tc.TenantID,
				Payload:   eventPayload,
				TraceID:   tc.TraceID,
				CreatedAt: created.CreatedAt.Time.UTC(),
			}); hErr != nil {
				return hErr
			}
		}
		return nil
	})
	if err != nil {
		return db.CoreEntityComment{}, err
	}
	return created, nil
}

// ListComments lists comments on (entityType, entityID) inside tc.TenantID.
func (s *Service) ListComments(ctx context.Context, tc txmanager.TxContext, entityType string, entityID uuid.UUID, includeInternal bool, limit int32) ([]db.CoreEntityComment, error) {
	if s == nil || s.txManager == nil {
		return nil, errors.New("collab: service is not initialized")
	}
	if limit <= 0 || limit > 200 {
		limit = defaultListLimit
	}
	var rows []db.CoreEntityComment
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		rows, qErr = db.New(tx).ListEntityComments(ctx, db.ListEntityCommentsParams{
			EntityType:      strings.TrimSpace(entityType),
			EntityID:        entityID,
			Limit:           limit,
			IncludeInternal: includeInternal,
		})
		return qErr
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// DeleteComment soft-deletes a comment after enforcing that either caller is the
// comment author or caller holds moderator permission ("core.collab.delete").
func (s *Service) DeleteComment(ctx context.Context, tc txmanager.TxContext, caller iam.Principal, commentID uuid.UUID) error {
	if s == nil || s.txManager == nil {
		return errors.New("collab: service is not initialized")
	}
	if commentID == uuid.Nil {
		return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "id", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}
	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}

	return s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		existing, qErr := q.GetEntityCommentByID(ctx, commentID)
		if qErr != nil {
			if errors.Is(qErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.collab.comment_not_found")
			}
			return qErr
		}

		callerMemID := caller.MembershipID
		if callerMemID == uuid.Nil && tc.UserID != uuid.Nil {
			if mem, mErr := q.GetTenantMembershipByUserID(ctx, tc.UserID); mErr == nil {
				callerMemID = mem.ID
			}
		}

		if existing.AuthorMembershipID != callerMemID {
			if authErr := iam.Authorize(ctx, s.cedar, "core.collab.delete", iam.NewTenantEntity(tc.TenantID, "").UID, nil); authErr != nil {
				return authErr
			}
		}

		_, dErr := q.SoftDeleteEntityComment(ctx, db.SoftDeleteEntityCommentParams{
			ID:        commentID,
			UpdatedBy: actor,
		})
		return dErr
	})
}

// AttachFile links a non-quarantined core.files record to (entityType, entityID),
// creates an activity record, and publishes an SSE event in one transaction.
func (s *Service) AttachFile(ctx context.Context, tc txmanager.TxContext, entityType string, entityID, fileID, uploaderMembershipID uuid.UUID) (db.CoreEntityAttachment, error) {
	if s == nil || s.txManager == nil {
		return db.CoreEntityAttachment{}, errors.New("collab: service is not initialized")
	}
	et := strings.TrimSpace(entityType)
	if et == "" || entityID == uuid.Nil || fileID == uuid.Nil {
		return db.CoreEntityAttachment{}, errcontract.ValidationFailed("err.validation.failed")
	}

	attID, err := uuid.NewV7()
	if err != nil {
		return db.CoreEntityAttachment{}, err
	}
	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}

	var created db.CoreEntityAttachment
	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		fileMeta, fErr := q.GetFileByID(ctx, fileID)
		if fErr != nil {
			if errors.Is(fErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.file.not_found")
			}
			return fErr
		}
		if fileMeta.ScanStatus == storage.ScanStatusQuarantined {
			return errcontract.PermissionDenied("err.file.quarantined")
		}

		memID := uploaderMembershipID
		if memID == uuid.Nil && tc.UserID != uuid.Nil {
			mem, mErr := q.GetTenantMembershipByUserID(ctx, tc.UserID)
			if mErr != nil {
				if errors.Is(mErr, pgx.ErrNoRows) {
					return errcontract.PermissionDenied("err.collab.membership_required")
				}
				return mErr
			}
			memID = mem.ID
		}
		if memID == uuid.Nil {
			return errcontract.PermissionDenied("err.collab.membership_required")
		}

		var qErr error
		created, qErr = q.CreateEntityAttachment(ctx, db.CreateEntityAttachmentParams{
			ID:                     attID,
			TenantID:               tc.TenantID,
			EntityType:             et,
			EntityID:               entityID,
			FileID:                 fileID,
			UploadedByMembershipID: memID,
			CreatedBy:              actor,
			UpdatedBy:              actor,
		})
		if qErr != nil {
			return qErr
		}

		metaPayload, _ := json.Marshal(map[string]any{
			"attachment_id": created.ID.String(),
			"file_id":       fileID.String(),
			"filename":      fileMeta.Filename,
			"mime_type":     fileMeta.MimeType,
			"size_bytes":    fileMeta.SizeBytes,
		})
		if _, aErr := RecordActivityTx(ctx, tx, tc, ActivityInput{
			EntityType:        et,
			EntityID:          entityID,
			ActorMembershipID: uuid.NullUUID{UUID: memID, Valid: true},
			ActivityType:      ActivityAttachment,
			Summary:           "Attached file: " + fileMeta.Filename,
			MetadataJSON:      metaPayload,
		}); aErr != nil {
			return aErr
		}

		if s.hub != nil {
			if hErr := s.hub.PublishTx(ctx, tx, realtime.Event{
				Type:      EventAttachmentAdded,
				TenantID:  tc.TenantID,
				Payload:   metaPayload,
				TraceID:   tc.TraceID,
				CreatedAt: created.CreatedAt.Time.UTC(),
			}); hErr != nil {
				return hErr
			}
		}
		return nil
	})
	if err != nil {
		return db.CoreEntityAttachment{}, err
	}
	return created, nil
}

// ListAttachments returns active attachments joined with file metadata inside tc.TenantID.
func (s *Service) ListAttachments(ctx context.Context, tc txmanager.TxContext, entityType string, entityID uuid.UUID) ([]db.ListEntityAttachmentsRow, error) {
	if s == nil || s.txManager == nil {
		return nil, errors.New("collab: service is not initialized")
	}
	var rows []db.ListEntityAttachmentsRow
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		rows, qErr = db.New(tx).ListEntityAttachments(ctx, db.ListEntityAttachmentsParams{
			EntityType: strings.TrimSpace(entityType),
			EntityID:   entityID,
		})
		return qErr
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// DetachFile soft-deletes an entity attachment link (leaving core.files intact).
func (s *Service) DetachFile(ctx context.Context, tc txmanager.TxContext, attachmentID uuid.UUID) error {
	if s == nil || s.txManager == nil {
		return errors.New("collab: service is not initialized")
	}
	if attachmentID == uuid.Nil {
		return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "id", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}
	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}
	return s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		_, qErr := db.New(tx).SoftDeleteEntityAttachment(ctx, db.SoftDeleteEntityAttachmentParams{
			ID:        attachmentID,
			UpdatedBy: actor,
		})
		if errors.Is(qErr, pgx.ErrNoRows) {
			return errcontract.NotFound("err.collab.attachment_not_found")
		}
		return qErr
	})
}

// ActivityInput defines parameters for appending an entity activity timeline entry.
type ActivityInput struct {
	EntityType        string
	EntityID          uuid.UUID
	ActorMembershipID uuid.NullUUID
	ActivityType      string
	Summary           string
	MetadataJSON      []byte
}

// RecordActivityTx inserts an activity timeline entry inside an existing tenant transaction.
func RecordActivityTx(ctx context.Context, tx pgx.Tx, tc txmanager.TxContext, in ActivityInput) (db.CoreEntityActivity, error) {
	if tx == nil {
		return db.CoreEntityActivity{}, errors.New("collab: tx is required")
	}
	id, err := uuid.NewV7()
	if err != nil {
		return db.CoreEntityActivity{}, err
	}
	meta := in.MetadataJSON
	if len(meta) == 0 {
		meta = []byte("{}")
	}
	return db.New(tx).CreateEntityActivity(ctx, db.CreateEntityActivityParams{
		ID:                id,
		TenantID:          tc.TenantID,
		EntityType:        strings.TrimSpace(in.EntityType),
		EntityID:          in.EntityID,
		ActorMembershipID: in.ActorMembershipID,
		ActivityType:      in.ActivityType,
		Summary:           strings.TrimSpace(in.Summary),
		MetadataJson:      meta,
		TraceID:           pgtype.Text{String: tc.TraceID, Valid: tc.TraceID != ""},
	})
}

// ListActivities retrieves recent timeline entries for (entityType, entityID).
func (s *Service) ListActivities(ctx context.Context, tc txmanager.TxContext, entityType string, entityID uuid.UUID, limit int32) ([]db.CoreEntityActivity, error) {
	if s == nil || s.txManager == nil {
		return nil, errors.New("collab: service is not initialized")
	}
	if limit <= 0 || limit > 200 {
		limit = defaultListLimit
	}
	var rows []db.CoreEntityActivity
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		rows, qErr = db.New(tx).ListEntityActivities(ctx, db.ListEntityActivitiesParams{
			EntityType: strings.TrimSpace(entityType),
			EntityID:   entityID,
			Limit:      limit,
		})
		return qErr
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// ExtractMentions parses unique @handle mentions from comment body preserving order.
func ExtractMentions(body string) []string {
	matches := mentionPattern.FindAllStringSubmatch(body, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(matches))
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		handle := strings.ToLower(m[1])
		if _, ok := seen[handle]; ok {
			continue
		}
		seen[handle] = struct{}{}
		out = append(out, handle)
	}
	return out
}

func summarizeBody(body string) string {
	const maxLen = 120
	clean := strings.Join(strings.Fields(body), " ")
	if len(clean) <= maxLen {
		return clean
	}
	return clean[:maxLen-3] + "..."
}

func uuidOrEmpty(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

func commentToProto(c db.CoreEntityComment) *collabv1.EntityComment {
	item := &collabv1.EntityComment{
		Id:                 c.ID.String(),
		TenantId:           c.TenantID.String(),
		EntityType:         c.EntityType,
		EntityId:           c.EntityID.String(),
		AuthorMembershipId: c.AuthorMembershipID.String(),
		Body:               c.Body,
		IsInternal:         c.IsInternal,
		Version:            c.Version,
	}
	if c.ParentCommentID.Valid {
		item.ParentCommentId = c.ParentCommentID.UUID.String()
	}
	if c.CreatedAt.Valid {
		item.CreatedAt = timestamppb.New(c.CreatedAt.Time.UTC())
	}
	if c.UpdatedAt.Valid {
		item.UpdatedAt = timestamppb.New(c.UpdatedAt.Time.UTC())
	}
	return item
}

func attachmentRowToProto(a db.ListEntityAttachmentsRow) *collabv1.EntityAttachment {
	item := &collabv1.EntityAttachment{
		Id:                     a.ID.String(),
		TenantId:               a.TenantID.String(),
		EntityType:             a.EntityType,
		EntityId:               a.EntityID.String(),
		FileId:                 a.FileID.String(),
		UploadedByMembershipId: a.UploadedByMembershipID.String(),
		Filename:               a.Filename,
		MimeType:               a.MimeType,
		SizeBytes:              a.SizeBytes,
		ScanStatus:             a.ScanStatus,
		ThumbnailObjectKey:     a.ThumbnailObjectKey.String,
	}
	if a.CreatedAt.Valid {
		item.CreatedAt = timestamppb.New(a.CreatedAt.Time.UTC())
	}
	return item
}

func attachmentModelToProto(a db.CoreEntityAttachment) *collabv1.EntityAttachment {
	item := &collabv1.EntityAttachment{
		Id:                     a.ID.String(),
		TenantId:               a.TenantID.String(),
		EntityType:             a.EntityType,
		EntityId:               a.EntityID.String(),
		FileId:                 a.FileID.String(),
		UploadedByMembershipId: a.UploadedByMembershipID.String(),
	}
	if a.CreatedAt.Valid {
		item.CreatedAt = timestamppb.New(a.CreatedAt.Time.UTC())
	}
	return item
}

func activityToProto(a db.CoreEntityActivity) *collabv1.EntityActivity {
	item := &collabv1.EntityActivity{
		Id:           a.ID.String(),
		TenantId:     a.TenantID.String(),
		EntityType:   a.EntityType,
		EntityId:     a.EntityID.String(),
		ActivityType: a.ActivityType,
		Summary:      a.Summary,
		MetadataJson: string(a.MetadataJson),
		TraceId:      a.TraceID.String,
	}
	if a.ActorMembershipID.Valid {
		item.ActorMembershipId = a.ActorMembershipID.UUID.String()
	}
	if a.CreatedAt.Valid {
		item.CreatedAt = timestamppb.New(a.CreatedAt.Time.UTC())
	}
	return item
}
