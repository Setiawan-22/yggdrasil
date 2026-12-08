package helpdesk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"buf.build/go/protovalidate"
	helpdeskdb "github.com/Setiawan-22/yggdrasil/examples/helpdesk/db"
	helpdeskv1 "github.com/Setiawan-22/yggdrasil/gen/go/helpdesk/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/helpdesk/v1/helpdeskv1connect"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	queryv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/query/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/notify"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/outbox"
	"github.com/Setiawan-22/yggdrasil/kernel/query"
	"github.com/Setiawan-22/yggdrasil/kernel/realtime"
	"github.com/Setiawan-22/yggdrasil/kernel/refregistry"
	"github.com/Setiawan-22/yggdrasil/kernel/sequence"
	"github.com/Setiawan-22/yggdrasil/kernel/storage"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/Setiawan-22/yggdrasil/kernel/workflow"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"github.com/shopspring/decimal"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var _ helpdeskv1connect.TicketServiceHandler = (*Service)(nil)

var ticketQuerySpec = query.EntitySpec{
	Columns: map[string]query.ColumnDef{
		"ticket_no":      {SQLColumn: "t.ticket_no", Type: query.TypeText, Filterable: true, Sortable: true, Searchable: true},
		"title":          {SQLColumn: "t.title", Type: query.TypeText, Filterable: true, Sortable: true, Searchable: true},
		"description":    {SQLColumn: "t.description", Type: query.TypeText, Filterable: false, Sortable: false, Searchable: true},
		"status":         {SQLColumn: "t.status", Type: query.TypeText, Filterable: true, Sortable: true, Searchable: true},
		"priority":       {SQLColumn: "t.priority", Type: query.TypeInt64, Filterable: true, Sortable: true, Searchable: false},
		"estimated_cost": {SQLColumn: "t.estimated_cost_minor", Type: query.TypeInt64, Filterable: true, Sortable: true, Searchable: false},
		"currency_code":  {SQLColumn: "t.currency_code", Type: query.TypeText, Filterable: true, Sortable: false, Searchable: false},
		"org_unit_id":    {SQLColumn: "t.org_unit_id", Type: query.TypeUUID, Filterable: true, Sortable: false, Searchable: false},
		"created_at":     {SQLColumn: "t.created_at", Type: query.TypeTimestamptz, Filterable: true, Sortable: true, Searchable: false},
		"id":             {SQLColumn: "t.id", Type: query.TypeUUID, Filterable: true, Sortable: true, Searchable: false},
	},
	DefaultSort: []query.SortDefault{
		{Field: "created_at", Desc: true},
	},
	IDColumn:        "id",
	DefaultPageSize: 25,
	MaxPageSize:     200,
}

// ServiceConfig configures the Helpdesk TicketService handler.
type ServiceConfig struct {
	TxManager   *txmanager.TxManager
	Cedar       *iam.CedarEngine
	Sequence    *sequence.Service
	RefRegistry *refregistry.Service
	FileService *storage.FileService
	Jobs        *jobs.Service
	Workflow    *workflow.Engine
	Notify      *notify.Service
	Hub         *realtime.Hub
	Logger      *slog.Logger
	Now         func() time.Time
}

// Service implements helpdeskv1connect.TicketServiceHandler with Cedar authorization,
// PostgreSQL FORCE RLS transactions, atomic sequences, outbox, River jobs, and storage.
type Service struct {
	txManager   *txmanager.TxManager
	cedar       *iam.CedarEngine
	sequence    *sequence.Service
	refRegistry *refregistry.Service
	fileService *storage.FileService
	jobs        *jobs.Service
	workflow    *workflow.Engine
	notify      *notify.Service
	hub         *realtime.Hub
	validator   protovalidate.Validator
	logger      *slog.Logger
	nowFn       func() time.Time
}

// NewService constructs a validated Helpdesk TicketService handler.
func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.TxManager == nil {
		return nil, errors.New("helpdesk: txmanager is required")
	}

	cedarEng := cfg.Cedar
	if cedarEng == nil {
		var err error
		cedarEng, err = NewCedarEngine()
		if err != nil {
			return nil, fmt.Errorf("helpdesk: initialize cedar engine: %w", err)
		}
	}

	seqSvc := cfg.Sequence
	if seqSvc == nil {
		var err error
		seqSvc, err = sequence.New(cfg.TxManager)
		if err != nil {
			return nil, fmt.Errorf("helpdesk: initialize sequence service: %w", err)
		}
	}

	refSvc := cfg.RefRegistry
	if refSvc == nil {
		var err error
		refSvc, err = refregistry.New(cfg.TxManager)
		if err != nil {
			return nil, fmt.Errorf("helpdesk: initialize reference registry: %w", err)
		}
	}

	validator, err := protovalidate.New()
	if err != nil {
		return nil, fmt.Errorf("helpdesk: initialize protovalidate: %w", err)
	}

	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}

	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	return &Service{
		txManager:   cfg.TxManager,
		cedar:       cedarEng,
		sequence:    seqSvc,
		refRegistry: refSvc,
		fileService: cfg.FileService,
		jobs:        cfg.Jobs,
		workflow:    cfg.Workflow,
		notify:      cfg.Notify,
		hub:         cfg.Hub,
		validator:   validator,
		logger:      logger,
		nowFn:       nowFn,
	}, nil
}

// ListTickets returns a Cedar-authorized, branch-scoped, cursor-paginated ticket page.
func (s *Service) ListTickets(ctx context.Context, req *helpdeskv1.ListTicketsRequest) (*helpdeskv1.ListTicketsResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := s.validator.Validate(req); err != nil {
		return nil, err
	}

	p, tc, err := s.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	tenantUID, tenantEntities := tenantEntityMap(p.TenantID)
	if err := iam.Authorize(ctx, s.cedar, "helpdesk.ticket.list", tenantUID, tenantEntities); err != nil {
		return nil, err
	}

	var branchScope uuid.UUID
	if err := iam.Authorize(ctx, s.cedar, "helpdesk.ticket.list_all_branches", tenantUID, tenantEntities); err != nil {
		if p.OrgUnitID == uuid.Nil {
			return nil, errcontract.PermissionDenied("err.iam.permission_denied")
		}
		branchScope = p.OrgUnitID
	}

	normQuery, err := normalizeTicketQuery(req.GetQuery())
	if err != nil {
		return nil, err
	}

	cq, err := query.Build(normQuery, ticketQuerySpec)
	if err != nil {
		return nil, err
	}

	args := make([]any, len(cq.Args), len(cq.Args)+2)
	copy(args, cq.Args)

	whereParts := []string{"t.deleted_at IS NULL", cq.WhereSQL}
	if branchScope != uuid.Nil {
		args = append(args, branchScope)
		whereParts = append(whereParts, fmt.Sprintf("t.org_unit_id = $%d", len(args)))
	}
	args = append(args, cq.Limit+1)
	limitParam := fmt.Sprintf("$%d", len(args))

	sqlStmt := fmt.Sprintf(`
SELECT
  t.id,
  t.tenant_id,
  t.org_unit_id,
  ou.name AS org_unit_name,
  t.ticket_no,
  t.title,
  t.description,
  t.status,
  t.priority,
  t.estimated_cost_minor,
  t.currency_code,
  t.requester_membership_id,
  t.assignee_membership_id,
  t.attachment_file_id,
  t.version,
  t.created_at,
  t.updated_at
FROM app_helpdesk.tickets t
JOIN core.org_units ou
  ON ou.tenant_id = t.tenant_id
 AND ou.id = t.org_unit_id
WHERE %s
ORDER BY %s
LIMIT %s`, strings.Join(whereParts, " AND "), cq.OrderBySQL, limitParam)

	var scanned []helpdeskdb.GetTicketByIDRow
	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, sqlStmt, args...)
		if err != nil {
			return err
		}
		defer rows.Close()

		for rows.Next() {
			var r helpdeskdb.GetTicketByIDRow
			if err := rows.Scan(
				&r.ID,
				&r.TenantID,
				&r.OrgUnitID,
				&r.OrgUnitName,
				&r.TicketNo,
				&r.Title,
				&r.Description,
				&r.Status,
				&r.Priority,
				&r.EstimatedCostMinor,
				&r.CurrencyCode,
				&r.RequesterMembershipID,
				&r.AssigneeMembershipID,
				&r.AttachmentFileID,
				&r.Version,
				&r.CreatedAt,
				&r.UpdatedAt,
			); err != nil {
				return err
			}
			scanned = append(scanned, r)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}

	totalReturned := len(scanned)
	visible := scanned
	if totalReturned > int(cq.Limit) {
		visible = scanned[:cq.Limit]
	}

	var cursorErr error
	pageInfo := query.BuildPageInfo(totalReturned, cq.Limit, func() string {
		if len(visible) == 0 {
			return ""
		}
		last := visible[len(visible)-1]
		encoded, encErr := encodeTicketCursor(cq.SortSpec, last)
		if encErr != nil {
			cursorErr = encErr
			return ""
		}
		return encoded
	})
	if cursorErr != nil {
		return nil, errcontract.Internal(cursorErr)
	}

	tickets := make([]*helpdeskv1.Ticket, len(visible))
	for i, r := range visible {
		tickets[i] = ticketRowToProto(r)
	}
	return &helpdeskv1.ListTicketsResponse{
		Tickets:  tickets,
		PageInfo: pageInfo,
	}, nil
}

// GetTicket loads a ticket, enforces Cedar helpdesk.ticket.read on the resource,
// and returns the ticket with its comments and attachments.
func (s *Service) GetTicket(ctx context.Context, req *helpdeskv1.GetTicketRequest) (*helpdeskv1.GetTicketResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := s.validator.Validate(req); err != nil {
		return nil, err
	}

	p, tc, err := s.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	ticketID, err := parseUUIDField("id", req.GetId())
	if err != nil {
		return nil, err
	}

	var (
		row         helpdeskdb.GetTicketByIDRow
		commentRows []helpdeskdb.ListTicketCommentsByTicketRow
		attachRows  []helpdeskdb.ListTicketAttachmentsByTicketRow
	)

	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := helpdeskdb.New(tx)
		var err error
		row, err = q.GetTicketByID(ctx, ticketID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errcontract.NotFound("err.helpdesk.ticket_not_found")
			}
			return err
		}

		ticketUID, entities := buildTicketEntity(row.TenantID, row.OrgUnitID, row.ID, row.Status, row.RequesterMembershipID, row.AssigneeMembershipID)
		if err := iam.Authorize(ctx, s.cedar, "helpdesk.ticket.read", ticketUID, entities); err != nil {
			return err
		}

		commentRows, err = q.ListTicketCommentsByTicket(ctx, ticketID)
		if err != nil {
			return err
		}
		attachRows, err = q.ListTicketAttachmentsByTicket(ctx, ticketID)
		return err
	})
	if err != nil {
		return nil, err
	}

	comments := make([]*helpdeskv1.TicketComment, len(commentRows))
	for i, c := range commentRows {
		comments[i] = commentListRowToProto(c)
	}
	attachments := make([]*helpdeskv1.TicketAttachment, len(attachRows))
	for i, a := range attachRows {
		attachments[i] = attachmentRowToProto(a)
	}

	_ = p
	return &helpdeskv1.GetTicketResponse{
		Ticket:      ticketRowToProto(row),
		Comments:    comments,
		Attachments: attachments,
	}, nil
}

// CreateTicket validates the request, authorizes the candidate Ygg::Ticket against Cedar,
// and atomically inserts the ticket, sequence, outbox event, and River notification job.
func (s *Service) CreateTicket(ctx context.Context, req *helpdeskv1.CreateTicketRequest) (*helpdeskv1.CreateTicketResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := s.validator.Validate(req); err != nil {
		return nil, err
	}

	p, tc, err := s.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	estimatedMinor, err := parseEstimatedCostMinor(req.GetEstimatedCost())
	if err != nil {
		return nil, err
	}
	currencyCode, err := normalizeCurrencyCode(req.GetCurrencyCode())
	if err != nil {
		return nil, err
	}
	statusStr, err := ticketStatusToDB(req.GetStatus(), true)
	if err != nil {
		return nil, err
	}

	orgUnitID := p.OrgUnitID
	if rawBranch := strings.TrimSpace(req.GetOrgUnitId()); rawBranch != "" {
		orgUnitID, err = parseUUIDField("org_unit_id", rawBranch)
		if err != nil {
			return nil, err
		}
	}
	if orgUnitID == uuid.Nil {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "org_unit_id",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}

	assigneeID, err := parseOptionalUUIDField("assignee_membership_id", req.GetAssigneeMembershipId())
	if err != nil {
		return nil, err
	}

	ticketID, err := uuid.NewV7()
	if err != nil {
		return nil, errcontract.Internal(fmt.Errorf("helpdesk: generate ticket uuidv7: %w", err))
	}

	// Enforce Cedar before touching branch/ticket rows so cross-branch agents fail closed.
	candUID, candEntities := buildTicketEntity(p.TenantID, orgUnitID, ticketID, statusStr, p.MembershipID, assigneeID)
	if err := iam.Authorize(ctx, s.cedar, "helpdesk.ticket.create", candUID, candEntities); err != nil {
		return nil, err
	}

	var (
		created    helpdeskdb.AppHelpdeskTicket
		branchName string
	)
	now := s.nowFn().UTC()
	actor := nullActorUUID(p.UserID)

	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := helpdeskdb.New(tx)

		branch, err := q.GetBranchByID(ctx, orgUnitID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
					Field:   "org_unit_id",
					Code:    "NOT_FOUND",
					I18NKey: "err.org_unit.not_found",
				})
			}
			return err
		}
		branchName = branch.Name

		if assigneeID.Valid {
			mem, err := q.GetMembershipByID(ctx, assigneeID.UUID)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
						Field:   "assignee_membership_id",
						Code:    "NOT_FOUND",
						I18NKey: "err.helpdesk.assignee_not_found",
					})
				}
				return err
			}
			if mem.Status != "active" {
				return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
					Field:   "assignee_membership_id",
					Code:    "INACTIVE_MEMBERSHIP",
					I18NKey: "err.helpdesk.assignee_inactive",
				})
			}
		}

		seqScope := fmt.Sprintf("helpdesk.ticket.%d", now.Year())
		seqPrefix := fmt.Sprintf("TKT-%d-", now.Year())
		seqRes, err := s.sequence.NextTx(ctx, tx, sequence.NextRequest{
			TenantID:  p.TenantID,
			ScopeKey:  seqScope,
			Prefix:    seqPrefix,
			PadLength: 4,
		})
		if err != nil {
			return err
		}

		created, err = q.InsertTicket(ctx, helpdeskdb.InsertTicketParams{
			ID:                    ticketID,
			TenantID:              p.TenantID,
			OrgUnitID:             orgUnitID,
			TicketNo:              seqRes.Formatted,
			Title:                 strings.TrimSpace(req.GetTitle()),
			Description:           strings.TrimSpace(req.GetDescription()),
			Status:                statusStr,
			Priority:              int16(req.GetPriority()),
			EstimatedCostMinor:    estimatedMinor,
			CurrencyCode:          currencyCode,
			RequesterMembershipID: p.MembershipID,
			AssigneeMembershipID:  assigneeID,
			AttachmentFileID:      uuid.NullUUID{},
			CreatedBy:             actor,
			UpdatedBy:             actor,
		})
		if err != nil {
			return err
		}

		if s.workflow != nil && created.Status == "open" {
			wfPayload := map[string]any{
				"priority":             PriorityLabel(created.Priority),
				"priority_num":         int64(created.Priority),
				"estimated_cost_minor": created.EstimatedCostMinor,
				"currency_code":        created.CurrencyCode,
				"org_unit_id":          created.OrgUnitID.String(),
				"title":                created.Title,
				"ticket_no":            created.TicketNo,
			}
			matched, wfErr := s.workflow.MatchesApprovalPolicyTx(
				ctx, tx, tc.TenantID,
				uuid.NullUUID{UUID: created.OrgUnitID, Valid: true},
				WorkflowKeyTicket, TransitionStartWork, wfPayload,
			)
			if wfErr != nil {
				return wfErr
			}
			if matched {
				trRes, trErr := s.workflow.TransitionInTx(ctx, tx, tc, workflow.TransitionRequest{
					WorkflowKey:   WorkflowKeyTicket,
					DefVersion:    WorkflowVersionTicket,
					EntityType:    EntityTypeTicket,
					EntityID:      created.ID,
					OrgUnitID:     uuid.NullUUID{UUID: created.OrgUnitID, Valid: true},
					TransitionKey: TransitionStartWork,
					Payload:       wfPayload,
				})
				if trErr != nil {
					return trErr
				}
				if trRes.Instance.CurrentState != "" {
					created.Status = trRes.Instance.CurrentState
					created.Version++
				}
			}
		}

		recipientMemID := p.MembershipID
		if assigneeID.Valid {
			recipientMemID = assigneeID.UUID
		}
		recipientUserID, recipientEmail := resolveMembershipRecipient(ctx, tx, recipientMemID)

		notifyArgs := TicketCreatedNotifyArgs{
			TenantID:       p.TenantID.String(),
			TicketID:       created.ID.String(),
			TicketNo:       created.TicketNo,
			Title:          created.Title,
			BranchName:     branchName,
			RecipientEmail: recipientEmail,
			TraceID:        tc.TraceID,
		}
		payloadBytes, err := json.Marshal(notifyArgs)
		if err != nil {
			return fmt.Errorf("helpdesk: marshal outbox event: %w", err)
		}

		idemToken := "helpdesk-ticket-created-" + created.ID.String()
		if _, err := outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       p.TenantID,
			Topic:          TopicTicketCreated,
			IdempotencyKey: idemToken,
			Payload:        payloadBytes,
			TraceID:        tc.TraceID,
		}); err != nil {
			return err
		}

		if s.notify != nil {
			memNull := uuid.NullUUID{UUID: recipientMemID, Valid: recipientMemID != uuid.Nil}
			userNull := uuid.NullUUID{UUID: recipientUserID, Valid: recipientUserID != uuid.Nil}
			ouNull := uuid.NullUUID{UUID: created.OrgUnitID, Valid: created.OrgUnitID != uuid.Nil}
			nTitle := fmt.Sprintf("Tiket Baru: %s", created.TicketNo)
			nBody := fmt.Sprintf("Tiket %s (%s) dibuat pada cabang %s dengan status %s.", created.TicketNo, created.Title, branchName, created.Status)
			if _, err := s.notify.EnqueueTx(ctx, tx, tc, notify.SendRequest{
				Channel:               notify.ChannelInApp,
				RecipientMembershipID: memNull,
				RecipientAddress:      recipientEmail,
				OrgUnitID:             ouNull,
				UserID:                userNull,
				TemplateKey:           "helpdesk.ticket.created",
				Title:                 nTitle,
				Body:                  nBody,
				Payload:               payloadBytes,
			}); err != nil {
				return err
			}
			if _, err := s.notify.EnqueueTx(ctx, tx, tc, notify.SendRequest{
				Channel:               notify.ChannelEmail,
				RecipientMembershipID: memNull,
				RecipientAddress:      recipientEmail,
				OrgUnitID:             ouNull,
				UserID:                userNull,
				TemplateKey:           "helpdesk.ticket.created",
				Title:                 nTitle,
				Body:                  nBody,
				Payload:               payloadBytes,
			}); err != nil {
				return err
			}
		} else if s.jobs != nil {
			if _, err := s.jobs.EnqueueTx(ctx, tx, notifyArgs, &river.InsertOpts{Queue: QueueHelpdesk}); err != nil {
				return err
			}
		}

		if err := publishTicketRealtimeTx(ctx, tx, s.hub, tc, created.OrgUnitID, created.ID, "created", created.Status); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	return &helpdeskv1.CreateTicketResponse{
		Ticket: modelToProto(created, branchName),
	}, nil
}

// UpdateTicket updates a ticket with Cedar resource authorization and optimistic version locking.
func (s *Service) UpdateTicket(ctx context.Context, req *helpdeskv1.UpdateTicketRequest) (*helpdeskv1.UpdateTicketResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := s.validator.Validate(req); err != nil {
		return nil, err
	}

	p, tc, err := s.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	ticketID, err := parseUUIDField("id", req.GetId())
	if err != nil {
		return nil, err
	}
	estimatedMinor, err := parseEstimatedCostMinor(req.GetEstimatedCost())
	if err != nil {
		return nil, err
	}
	currencyCode, err := normalizeCurrencyCode(req.GetCurrencyCode())
	if err != nil {
		return nil, err
	}
	statusStr, err := ticketStatusToDB(req.GetStatus(), false)
	if err != nil {
		return nil, err
	}
	assigneeID, err := parseOptionalUUIDField("assignee_membership_id", req.GetAssigneeMembershipId())
	if err != nil {
		return nil, err
	}

	var (
		updated    helpdeskdb.AppHelpdeskTicket
		branchName string
	)
	actor := nullActorUUID(p.UserID)

	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := helpdeskdb.New(tx)
		existing, err := q.GetTicketByID(ctx, ticketID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errcontract.NotFound("err.helpdesk.ticket_not_found")
			}
			return err
		}
		branchName = existing.OrgUnitName

		ticketUID, entities := buildTicketEntity(existing.TenantID, existing.OrgUnitID, existing.ID, existing.Status, existing.RequesterMembershipID, existing.AssigneeMembershipID)
		if err := iam.Authorize(ctx, s.cedar, "helpdesk.ticket.update", ticketUID, entities); err != nil {
			return err
		}

		if assigneeID.Valid {
			mem, err := q.GetMembershipByID(ctx, assigneeID.UUID)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
						Field:   "assignee_membership_id",
						Code:    "NOT_FOUND",
						I18NKey: "err.helpdesk.assignee_not_found",
					})
				}
				return err
			}
			if mem.Status != "active" {
				return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
					Field:   "assignee_membership_id",
					Code:    "INACTIVE_MEMBERSHIP",
					I18NKey: "err.helpdesk.assignee_inactive",
				})
			}
		}

		updated, err = q.UpdateTicketOptimistic(ctx, helpdeskdb.UpdateTicketOptimisticParams{
			ID:                   ticketID,
			Version:              req.GetVersion(),
			Title:                strings.TrimSpace(req.GetTitle()),
			Description:          strings.TrimSpace(req.GetDescription()),
			Status:               statusStr,
			Priority:             int16(req.GetPriority()),
			EstimatedCostMinor:   estimatedMinor,
			CurrencyCode:         currencyCode,
			AssigneeMembershipID: assigneeID,
			UpdatedBy:            actor,
		})
		if err == nil {
			return publishTicketRealtimeTx(ctx, tx, s.hub, tc, updated.OrgUnitID, updated.ID, "updated", updated.Status)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		latest, getErr := q.GetTicketByID(ctx, ticketID)
		if getErr == nil {
			return errcontract.VersionConflict("err.concurrency.version_conflict").WithParams(map[string]string{
				"expected_version": strconv.FormatInt(latest.Version, 10),
			})
		}
		if errors.Is(getErr, pgx.ErrNoRows) {
			return errcontract.NotFound("err.helpdesk.ticket_not_found")
		}
		return getErr
	})
	if err != nil {
		return nil, err
	}

	return &helpdeskv1.UpdateTicketResponse{
		Ticket: modelToProto(updated, branchName),
	}, nil
}

// DeleteTicket enforces Cedar helpdesk.ticket.delete and ReferenceRegistry guards before soft-deleting.
func (s *Service) DeleteTicket(ctx context.Context, req *helpdeskv1.DeleteTicketRequest) (*helpdeskv1.DeleteTicketResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := s.validator.Validate(req); err != nil {
		return nil, err
	}

	p, tc, err := s.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	ticketID, err := parseUUIDField("id", req.GetId())
	if err != nil {
		return nil, err
	}
	actor := nullActorUUID(p.UserID)

	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := helpdeskdb.New(tx)
		existing, err := q.GetTicketByID(ctx, ticketID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errcontract.NotFound("err.helpdesk.ticket_not_found")
			}
			return err
		}

		ticketUID, entities := buildTicketEntity(existing.TenantID, existing.OrgUnitID, existing.ID, existing.Status, existing.RequesterMembershipID, existing.AssigneeMembershipID)
		if err := iam.Authorize(ctx, s.cedar, "helpdesk.ticket.delete", ticketUID, entities); err != nil {
			return err
		}

		if err := s.refRegistry.GuardDeleteTx(ctx, tx, "helpdesk.ticket", ticketID); err != nil {
			return err
		}

		if _, err := q.SoftDeleteTicket(ctx, helpdeskdb.SoftDeleteTicketParams{
			ID:        ticketID,
			UpdatedBy: actor,
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errcontract.NotFound("err.helpdesk.ticket_not_found")
			}
			return err
		}
		return publishTicketRealtimeTx(ctx, tx, s.hub, tc, existing.OrgUnitID, existing.ID, "deleted", existing.Status)
	})
	if err != nil {
		return nil, err
	}

	return &helpdeskv1.DeleteTicketResponse{Deleted: true}, nil
}

// AddComment authorizes helpdesk.ticket.comment on the target ticket and appends a comment.
func (s *Service) AddComment(ctx context.Context, req *helpdeskv1.AddCommentRequest) (*helpdeskv1.AddCommentResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := s.validator.Validate(req); err != nil {
		return nil, err
	}

	p, tc, err := s.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	ticketID, err := parseUUIDField("ticket_id", req.GetTicketId())
	if err != nil {
		return nil, err
	}

	body := strings.TrimSpace(req.GetBody())
	if body == "" {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "body",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}

	commentID, err := uuid.NewV7()
	if err != nil {
		return nil, errcontract.Internal(fmt.Errorf("helpdesk: generate comment uuidv7: %w", err))
	}

	var (
		created    helpdeskdb.AppHelpdeskTicketComment
		authorName string
	)
	actor := nullActorUUID(p.UserID)

	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := helpdeskdb.New(tx)
		existing, err := q.GetTicketByID(ctx, ticketID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errcontract.NotFound("err.helpdesk.ticket_not_found")
			}
			return err
		}

		ticketUID, entities := buildTicketEntity(existing.TenantID, existing.OrgUnitID, existing.ID, existing.Status, existing.RequesterMembershipID, existing.AssigneeMembershipID)
		if err := iam.Authorize(ctx, s.cedar, "helpdesk.ticket.comment", ticketUID, entities); err != nil {
			return err
		}

		created, err = q.InsertTicketComment(ctx, helpdeskdb.InsertTicketCommentParams{
			ID:                 commentID,
			TenantID:           p.TenantID,
			TicketID:           ticketID,
			AuthorMembershipID: p.MembershipID,
			Body:               body,
			CreatedBy:          actor,
			UpdatedBy:          actor,
		})
		if err != nil {
			return err
		}

		authorName = resolveUserDisplayName(ctx, tx, p.UserID)
		return publishTicketRealtimeTx(ctx, tx, s.hub, tc, existing.OrgUnitID, existing.ID, "commented", existing.Status)
	})
	if err != nil {
		return nil, err
	}

	return &helpdeskv1.AddCommentResponse{
		Comment: &helpdeskv1.TicketComment{
			Id:                 created.ID.String(),
			TicketId:           created.TicketID.String(),
			AuthorMembershipId: created.AuthorMembershipID.String(),
			AuthorName:         authorName,
			Body:               created.Body,
			CreatedAt:          toTimestamppb(created.CreatedAt),
		},
	}, nil
}

// UploadAttachment verifies filename safety, ticket visibility, and Cedar permissions
// before writing the blob through kernel/storage and linking it to the ticket.
func (s *Service) UploadAttachment(ctx context.Context, req *helpdeskv1.UploadAttachmentRequest) (*helpdeskv1.UploadAttachmentResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := s.validator.Validate(req); err != nil {
		return nil, err
	}
	if s.fileService == nil {
		return nil, errcontract.Internal(errors.New("helpdesk: file service is not configured"))
	}

	p, tc, err := s.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	ticketID, err := parseUUIDField("ticket_id", req.GetTicketId())
	if err != nil {
		return nil, err
	}

	filename, err := validateAttachmentFilename(req.GetFilename())
	if err != nil {
		return nil, err
	}
	mimeType, err := validateAttachmentMimeType(req.GetMimeType())
	if err != nil {
		return nil, err
	}

	// Verify ticket existence under RLS and Cedar permissions before persisting blob bytes.
	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := helpdeskdb.New(tx)
		existing, err := q.GetTicketByID(ctx, ticketID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errcontract.NotFound("err.helpdesk.ticket_not_found")
			}
			return err
		}
		ticketUID, entities := buildTicketEntity(existing.TenantID, existing.OrgUnitID, existing.ID, existing.Status, existing.RequesterMembershipID, existing.AssigneeMembershipID)
		return iam.Authorize(ctx, s.cedar, "helpdesk.ticket.attach", ticketUID, entities)
	})
	if err != nil {
		return nil, err
	}

	uploadedFile, err := s.fileService.Upload(ctx, tc, storage.UploadInput{
		Filename: filename,
		MimeType: mimeType,
		Reader:   bytes.NewReader(req.GetContent()),
	})
	if err != nil {
		return nil, err
	}

	attachmentID, err := uuid.NewV7()
	if err != nil {
		s.cleanupUploadedFile(ctx, tc, uploadedFile.ID, uploadedFile.Version)
		return nil, errcontract.Internal(fmt.Errorf("helpdesk: generate attachment uuidv7: %w", err))
	}

	var (
		attRow     helpdeskdb.AppHelpdeskTicketAttachment
		updated    helpdeskdb.AppHelpdeskTicket
		branchName string
	)
	actor := nullActorUUID(p.UserID)

	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := helpdeskdb.New(tx)
		existing, err := q.GetTicketByID(ctx, ticketID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errcontract.NotFound("err.helpdesk.ticket_not_found")
			}
			return err
		}
		branchName = existing.OrgUnitName

		ticketUID, entities := buildTicketEntity(existing.TenantID, existing.OrgUnitID, existing.ID, existing.Status, existing.RequesterMembershipID, existing.AssigneeMembershipID)
		if err := iam.Authorize(ctx, s.cedar, "helpdesk.ticket.attach", ticketUID, entities); err != nil {
			return err
		}

		attRow, err = q.InsertTicketAttachment(ctx, helpdeskdb.InsertTicketAttachmentParams{
			ID:        attachmentID,
			TenantID:  p.TenantID,
			TicketID:  ticketID,
			FileID:    uploadedFile.ID,
			CreatedBy: actor,
		})
		if err != nil {
			return err
		}

		updated, err = q.SetTicketPrimaryAttachment(ctx, helpdeskdb.SetTicketPrimaryAttachmentParams{
			ID:               ticketID,
			AttachmentFileID: uuid.NullUUID{UUID: uploadedFile.ID, Valid: true},
			UpdatedBy:        actor,
		})
		return err
	})
	if err != nil {
		s.cleanupUploadedFile(ctx, tc, uploadedFile.ID, uploadedFile.Version)
		return nil, err
	}

	return &helpdeskv1.UploadAttachmentResponse{
		Attachment: &helpdeskv1.TicketAttachment{
			Id:        attRow.ID.String(),
			TicketId:  attRow.TicketID.String(),
			FileId:    uploadedFile.ID.String(),
			Filename:  uploadedFile.Filename,
			MimeType:  uploadedFile.MimeType,
			SizeBytes: uploadedFile.SizeBytes,
			Sha256:    uploadedFile.Sha256,
			CreatedAt: toTimestamppb(attRow.CreatedAt),
		},
		Ticket: modelToProto(updated, branchName),
	}, nil
}

// GetQueueSummary returns status totals and per-branch ticket counts scoped to caller permissions.
func (s *Service) GetQueueSummary(ctx context.Context, req *helpdeskv1.GetQueueSummaryRequest) (*helpdeskv1.GetQueueSummaryResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}

	p, tc, err := s.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	tenantUID, tenantEntities := tenantEntityMap(p.TenantID)
	if err := iam.Authorize(ctx, s.cedar, "helpdesk.summary.read", tenantUID, tenantEntities); err != nil {
		return nil, err
	}

	canListAll := iam.Authorize(ctx, s.cedar, "helpdesk.ticket.list_all_branches", tenantUID, tenantEntities) == nil
	if !canListAll && p.OrgUnitID == uuid.Nil {
		return nil, errcontract.PermissionDenied("err.iam.permission_denied")
	}

	var (
		orgUnitFilter uuid.NullUUID
		statusRows    []helpdeskdb.GetQueueSummaryByStatusRow
		branchRows    []helpdeskdb.GetQueueSummaryByBranchRow
	)
	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := helpdeskdb.New(tx)
		if !canListAll {
			orgUnitFilter = uuid.NullUUID{UUID: p.OrgUnitID, Valid: true}
		} else if p.OrgUnitID != uuid.Nil {
			ou, ouErr := q.GetBranchByID(ctx, p.OrgUnitID)
			if ouErr != nil && !errors.Is(ouErr, pgx.ErrNoRows) {
				return ouErr
			}
			if ouErr == nil && ou.Kind != "company" {
				orgUnitFilter = uuid.NullUUID{UUID: p.OrgUnitID, Valid: true}
			}
		}

		var err error
		statusRows, err = q.GetQueueSummaryByStatus(ctx, orgUnitFilter)
		if err != nil {
			return err
		}
		branchRows, err = q.GetQueueSummaryByBranch(ctx, orgUnitFilter)
		return err
	})
	if err != nil {
		return nil, err
	}

	resp := &helpdeskv1.GetQueueSummaryResponse{}
	for _, st := range statusRows {
		resp.TotalCount += st.Total
		switch st.Status {
		case "open":
			resp.OpenCount += st.Total
		case "in_progress":
			resp.InProgressCount += st.Total
		case "resolved":
			resp.ResolvedCount += st.Total
		case "closed":
			resp.ClosedCount += st.Total
		}
	}

	resp.Branches = make([]*helpdeskv1.BranchQueueStats, len(branchRows))
	for i, b := range branchRows {
		resp.Branches[i] = &helpdeskv1.BranchQueueStats{
			OrgUnitId:       b.OrgUnitID.String(),
			OrgUnitCode:     b.OrgUnitCode,
			OrgUnitName:     b.OrgUnitName,
			TotalCount:      b.TotalCount,
			OpenCount:       b.OpenCount,
			InProgressCount: b.InProgressCount,
			ResolvedCount:   b.ResolvedCount,
			ClosedCount:     b.ClosedCount,
		}
	}
	return resp, nil
}

// ListBranches returns active company/branch org units visible in the caller's tenant.
func (s *Service) ListBranches(ctx context.Context, req *helpdeskv1.ListBranchesRequest) (*helpdeskv1.ListBranchesResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}

	p, tc, err := s.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	tenantUID, tenantEntities := tenantEntityMap(p.TenantID)
	if err := iam.Authorize(ctx, s.cedar, "helpdesk.ticket.list", tenantUID, tenantEntities); err != nil {
		return nil, err
	}

	canListAll := iam.Authorize(ctx, s.cedar, "helpdesk.ticket.list_all_branches", tenantUID, tenantEntities) == nil

	var rows []helpdeskdb.ListActiveBranchesRow
	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var err error
		rows, err = helpdeskdb.New(tx).ListActiveBranches(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}

	if !canListAll {
		filtered := rows[:0]
		for _, b := range rows {
			if b.ID == p.OrgUnitID {
				filtered = append(filtered, b)
			}
		}
		rows = filtered
	}

	branches := make([]*helpdeskv1.BranchSummary, len(rows))
	for i, b := range rows {
		branches[i] = &helpdeskv1.BranchSummary{
			Id:   b.ID.String(),
			Code: b.Code,
			Name: b.Name,
			Kind: b.Kind,
			Path: b.Path,
		}
	}
	return &helpdeskv1.ListBranchesResponse{Branches: branches}, nil
}

func (s *Service) requireCaller(ctx context.Context) (iam.Principal, txmanager.TxContext, error) {
	p := iam.PrincipalFromContext(ctx)
	if !p.Authenticated {
		return iam.Principal{}, txmanager.TxContext{}, errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	if p.TenantID == uuid.Nil || p.UserID == uuid.Nil || p.MembershipID == uuid.Nil {
		return iam.Principal{}, txmanager.TxContext{}, errcontract.PermissionDenied("err.iam.permission_denied")
	}

	traceID := obs.TraceIDFromContext(ctx)
	if !obs.IsSafeTraceID(traceID) {
		traceID = obs.ResolveTraceID("", "")
	}

	return p, txmanager.TxContext{
		TenantID:      p.TenantID,
		UserID:        p.UserID,
		TraceID:       traceID,
		PrincipalType: p.PrincipalType,
	}, nil
}

func (s *Service) cleanupUploadedFile(ctx context.Context, tc txmanager.TxContext, fileID uuid.UUID, version int64) {
	if s.fileService == nil || fileID == uuid.Nil {
		return
	}
	cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := s.fileService.SoftDelete(cleanCtx, tc, fileID, version); err != nil {
		s.logger.ErrorContext(obs.WithTenantID(cleanCtx, tc.TenantID.String()), "helpdesk cleanup orphaned uploaded file failed",
			"file_id", fileID.String(),
			"error", err,
		)
	}
}

func tenantEntityMap(tenantID uuid.UUID) (cedar.EntityUID, cedar.EntityGetter) {
	uid := cedar.NewEntityUID("Ygg::Tenant", cedar.String(tenantID.String()))
	return uid, cedar.EntityMap{uid: iam.NewTenantEntity(tenantID, "active")}
}

func parseUUIDField(field, raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(strings.TrimSpace(raw))
	if err != nil || id == uuid.Nil {
		return uuid.Nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   field,
			Code:    "INVALID_UUID",
			I18NKey: "err.validation.invalid_uuid",
		})
	}
	return id, nil
}

func parseOptionalUUIDField(field, raw string) (uuid.NullUUID, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return uuid.NullUUID{}, nil
	}
	id, err := parseUUIDField(field, trimmed)
	if err != nil {
		return uuid.NullUUID{}, err
	}
	return uuid.NullUUID{UUID: id, Valid: true}, nil
}

func parseEstimatedCostMinor(raw string) (int64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, nil
	}
	d, err := decimal.NewFromString(trimmed)
	if err != nil || d.IsNegative() {
		return 0, invalidEstimatedCostErr()
	}
	shifted := d.Shift(2)
	if !shifted.IsInteger() {
		return 0, invalidEstimatedCostErr()
	}
	bi := shifted.BigInt()
	if !bi.IsInt64() {
		return 0, invalidEstimatedCostErr()
	}
	return bi.Int64(), nil
}

func invalidEstimatedCostErr() *errcontract.Error {
	return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
		Field:   "estimated_cost",
		Code:    "INVALID_DECIMAL",
		I18NKey: "err.validation.invalid_decimal",
	})
}

func formatEstimatedCost(minor int64) string {
	return decimal.New(minor, -2).StringFixed(2)
}

func normalizeCurrencyCode(raw string) (string, error) {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if code == "" {
		return "IDR", nil
	}
	if len(code) != 3 {
		return "", invalidCurrencyErr()
	}
	for i := 0; i < 3; i++ {
		if code[i] < 'A' || code[i] > 'Z' {
			return "", invalidCurrencyErr()
		}
	}
	return code, nil
}

func invalidCurrencyErr() *errcontract.Error {
	return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
		Field:   "currency_code",
		Code:    "INVALID_FORMAT",
		I18NKey: "err.validation.invalid_currency",
	})
}

func ticketStatusToDB(status helpdeskv1.TicketStatus, allowUnspecified bool) (string, error) {
	switch status {
	case helpdeskv1.TicketStatus_TICKET_STATUS_UNSPECIFIED:
		if allowUnspecified {
			return "open", nil
		}
		return "", errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "status",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	case helpdeskv1.TicketStatus_TICKET_STATUS_OPEN:
		return "open", nil
	case helpdeskv1.TicketStatus_TICKET_STATUS_PENDING_APPROVAL:
		return "pending_approval", nil
	case helpdeskv1.TicketStatus_TICKET_STATUS_IN_PROGRESS:
		return "in_progress", nil
	case helpdeskv1.TicketStatus_TICKET_STATUS_RESOLVED:
		return "resolved", nil
	case helpdeskv1.TicketStatus_TICKET_STATUS_CLOSED:
		return "closed", nil
	default:
		return "", errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "status",
			Code:    "INVALID_ENUM",
			I18NKey: "err.validation.invalid_enum",
		})
	}
}

func dbStatusToProto(raw string) helpdeskv1.TicketStatus {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "open":
		return helpdeskv1.TicketStatus_TICKET_STATUS_OPEN
	case "pending_approval":
		return helpdeskv1.TicketStatus_TICKET_STATUS_PENDING_APPROVAL
	case "in_progress":
		return helpdeskv1.TicketStatus_TICKET_STATUS_IN_PROGRESS
	case "resolved":
		return helpdeskv1.TicketStatus_TICKET_STATUS_RESOLVED
	case "closed":
		return helpdeskv1.TicketStatus_TICKET_STATUS_CLOSED
	default:
		return helpdeskv1.TicketStatus_TICKET_STATUS_UNSPECIFIED
	}
}

func normalizeTicketQuery(raw *queryv1.QueryRequest) (*queryv1.QueryRequest, error) {
	if raw == nil {
		return nil, nil
	}
	cloned := proto.Clone(raw).(*queryv1.QueryRequest)
	for _, f := range cloned.GetFilters() {
		if f == nil {
			continue
		}
		switch f.GetField() {
		case "status":
			if f.GetOperator() == queryv1.FilterOperator_FILTER_OPERATOR_IN {
				vals := f.GetValues()
				for i, v := range vals {
					vals[i] = normalizeStatusFilterValue(v)
				}
			} else if f.GetValue() != "" {
				f.Value = normalizeStatusFilterValue(f.GetValue())
			}
		case "estimated_cost":
			if f.GetOperator() == queryv1.FilterOperator_FILTER_OPERATOR_IN {
				vals := f.GetValues()
				for i, v := range vals {
					norm, err := normalizeEstimatedCostFilter(v)
					if err != nil {
						return nil, err
					}
					vals[i] = norm
				}
			} else if f.GetOperator() != queryv1.FilterOperator_FILTER_OPERATOR_IS_NULL &&
				f.GetOperator() != queryv1.FilterOperator_FILTER_OPERATOR_IS_NOT_NULL {
				norm, err := normalizeEstimatedCostFilter(f.GetValue())
				if err != nil {
					return nil, err
				}
				f.Value = norm
			}
		}
	}
	return cloned, nil
}

func normalizeStatusFilterValue(raw string) string {
	trimmed := strings.TrimSpace(raw)
	switch strings.ToUpper(trimmed) {
	case "TICKET_STATUS_OPEN", "OPEN", "1":
		return "open"
	case "TICKET_STATUS_IN_PROGRESS", "IN_PROGRESS", "2":
		return "in_progress"
	case "TICKET_STATUS_RESOLVED", "RESOLVED", "3":
		return "resolved"
	case "TICKET_STATUS_CLOSED", "CLOSED", "4":
		return "closed"
	case "TICKET_STATUS_PENDING_APPROVAL", "PENDING_APPROVAL", "5":
		return "pending_approval"
	default:
		return strings.ToLower(trimmed)
	}
}

func normalizeEstimatedCostFilter(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if strings.ContainsRune(trimmed, '.') {
		minor, err := parseEstimatedCostMinor(trimmed)
		if err != nil {
			return "", err
		}
		return strconv.FormatInt(minor, 10), nil
	}
	if _, err := strconv.ParseInt(trimmed, 10, 64); err != nil {
		return "", invalidEstimatedCostErr()
	}
	return trimmed, nil
}

func encodeTicketCursor(sortSpec []query.SortClauseResolved, row helpdeskdb.GetTicketByIDRow) (string, error) {
	vals := make([]any, len(sortSpec))
	for i, s := range sortSpec {
		switch s.Field {
		case "id":
			vals[i] = row.ID
		case "ticket_no":
			vals[i] = row.TicketNo
		case "title":
			vals[i] = row.Title
		case "status":
			vals[i] = row.Status
		case "priority":
			vals[i] = int64(row.Priority)
		case "estimated_cost":
			vals[i] = row.EstimatedCostMinor
		case "created_at":
			vals[i] = row.CreatedAt
		default:
			return "", fmt.Errorf("helpdesk: unsupported sort field %q in cursor", s.Field)
		}
	}
	return query.EncodeCursor(sortSpec, vals...)
}

func ticketRowToProto(r helpdeskdb.GetTicketByIDRow) *helpdeskv1.Ticket {
	return &helpdeskv1.Ticket{
		Id:                    r.ID.String(),
		TicketNo:              r.TicketNo,
		Title:                 r.Title,
		Description:           r.Description,
		Status:                dbStatusToProto(r.Status),
		Priority:              int32(r.Priority),
		EstimatedCost:         formatEstimatedCost(r.EstimatedCostMinor),
		CurrencyCode:          strings.TrimSpace(r.CurrencyCode),
		OrgUnitId:             r.OrgUnitID.String(),
		OrgUnitName:           r.OrgUnitName,
		RequesterMembershipId: r.RequesterMembershipID.String(),
		AssigneeMembershipId:  nullUUIDString(r.AssigneeMembershipID),
		AttachmentFileId:      nullUUIDString(r.AttachmentFileID),
		Version:               r.Version,
		CreatedAt:             toTimestamppb(r.CreatedAt),
		UpdatedAt:             toTimestamppb(r.UpdatedAt),
	}
}

func modelToProto(t helpdeskdb.AppHelpdeskTicket, orgUnitName string) *helpdeskv1.Ticket {
	return &helpdeskv1.Ticket{
		Id:                    t.ID.String(),
		TicketNo:              t.TicketNo,
		Title:                 t.Title,
		Description:           t.Description,
		Status:                dbStatusToProto(t.Status),
		Priority:              int32(t.Priority),
		EstimatedCost:         formatEstimatedCost(t.EstimatedCostMinor),
		CurrencyCode:          strings.TrimSpace(t.CurrencyCode),
		OrgUnitId:             t.OrgUnitID.String(),
		OrgUnitName:           orgUnitName,
		RequesterMembershipId: t.RequesterMembershipID.String(),
		AssigneeMembershipId:  nullUUIDString(t.AssigneeMembershipID),
		AttachmentFileId:      nullUUIDString(t.AttachmentFileID),
		Version:               t.Version,
		CreatedAt:             toTimestamppb(t.CreatedAt),
		UpdatedAt:             toTimestamppb(t.UpdatedAt),
	}
}

func commentListRowToProto(r helpdeskdb.ListTicketCommentsByTicketRow) *helpdeskv1.TicketComment {
	return &helpdeskv1.TicketComment{
		Id:                 r.ID.String(),
		TicketId:           r.TicketID.String(),
		AuthorMembershipId: r.AuthorMembershipID.String(),
		AuthorName:         r.AuthorName,
		Body:               r.Body,
		CreatedAt:          toTimestamppb(r.CreatedAt),
	}
}

func attachmentRowToProto(r helpdeskdb.ListTicketAttachmentsByTicketRow) *helpdeskv1.TicketAttachment {
	return &helpdeskv1.TicketAttachment{
		Id:        r.ID.String(),
		TicketId:  r.TicketID.String(),
		FileId:    r.FileID.String(),
		Filename:  r.Filename,
		MimeType:  r.MimeType,
		SizeBytes: r.SizeBytes,
		Sha256:    r.Sha256,
		CreatedAt: toTimestamppb(r.CreatedAt),
	}
}

func nullUUIDString(id uuid.NullUUID) string {
	if !id.Valid || id.UUID == uuid.Nil {
		return ""
	}
	return id.UUID.String()
}

func nullActorUUID(id uuid.UUID) uuid.NullUUID {
	if id == uuid.Nil {
		return uuid.NullUUID{}
	}
	return uuid.NullUUID{UUID: id, Valid: true}
}

func toTimestamppb(ts pgtype.Timestamptz) *timestamppb.Timestamp {
	if !ts.Valid {
		return nil
	}
	return timestamppb.New(ts.Time.UTC())
}

func validateAttachmentFilename(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" || len(name) > 255 || !utf8.ValidString(name) {
		return "", invalidFilenameErr()
	}
	if name == "." || name == ".." || strings.Contains(name, "..") || strings.HasPrefix(name, ".") {
		return "", invalidFilenameErr()
	}
	if strings.ContainsAny(name, `/\:`) {
		return "", invalidFilenameErr()
	}
	for i := 0; i < len(name); i++ {
		if name[i] < 0x20 || name[i] == 0x7f {
			return "", invalidFilenameErr()
		}
	}
	return name, nil
}

func invalidFilenameErr() *errcontract.Error {
	return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
		Field:   "filename",
		Code:    "INVALID_FILENAME",
		I18NKey: "err.storage.invalid_filename",
	})
}

func validateAttachmentMimeType(raw string) (string, error) {
	mt := strings.TrimSpace(raw)
	if mt == "" {
		return "application/octet-stream", nil
	}
	if len(mt) > 128 || !utf8.ValidString(mt) {
		return "", errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "mime_type",
			Code:    "INVALID_FORMAT",
			I18NKey: "err.validation.invalid_mime_type",
		})
	}
	for i := 0; i < len(mt); i++ {
		if mt[i] < 0x20 || mt[i] == 0x7f {
			return "", errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "mime_type",
				Code:    "INVALID_FORMAT",
				I18NKey: "err.validation.invalid_mime_type",
			})
		}
	}
	return mt, nil
}

func resolveMembershipRecipient(ctx context.Context, tx pgx.Tx, membershipID uuid.UUID) (uuid.UUID, string) {
	var userID uuid.UUID
	var email string
	err := tx.QueryRow(ctx, `
SELECT tm.user_id, u.email
FROM core.tenant_memberships tm
JOIN core.users u ON u.id = tm.user_id
WHERE tm.id = $1
  AND tm.deleted_at IS NULL
  AND u.deleted_at IS NULL`, membershipID).Scan(&userID, &email)
	if err != nil {
		return uuid.Nil, defaultRecipientAddr
	}
	trimmed := strings.TrimSpace(email)
	if trimmed == "" {
		return userID, defaultRecipientAddr
	}
	return userID, trimmed
}

func publishTicketRealtimeTx(
	ctx context.Context,
	tx pgx.Tx,
	hub *realtime.Hub,
	tc txmanager.TxContext,
	orgUnitID uuid.UUID,
	ticketID uuid.UUID,
	action string,
	status string,
) error {
	if hub == nil {
		return nil
	}
	payloadBytes, err := json.Marshal(map[string]any{
		"entity_type": EntityTypeTicket,
		"entity_id":   ticketID.String(),
		"action":      action,
		"status":      status,
	})
	if err != nil {
		return err
	}
	return hub.PublishTx(ctx, tx, realtime.Event{
		Type:      "entity.changed",
		TenantID:  tc.TenantID,
		OrgUnitID: uuid.NullUUID{UUID: orgUnitID, Valid: orgUnitID != uuid.Nil},
		TraceID:   tc.TraceID,
		Payload:   payloadBytes,
	})
}

func resolveUserDisplayName(ctx context.Context, tx pgx.Tx, userID uuid.UUID) string {
	var name string
	err := tx.QueryRow(ctx, `
SELECT COALESCE(NULLIF(display_name, ''), email, '')
FROM core.users
WHERE id = $1
  AND deleted_at IS NULL`, userID).Scan(&name)
	if err != nil {
		return ""
	}
	return name
}
