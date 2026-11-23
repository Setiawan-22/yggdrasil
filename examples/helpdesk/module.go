package helpdesk

import (
	"context"
	"errors"
	"net/http"

	connect "connectrpc.com/connect/v2"
	helpdeskv1 "github.com/Setiawan-22/yggdrasil/gen/go/helpdesk/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/helpdesk/v1/helpdeskv1connect"
	shellv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/shell/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/uischema"
)

// SchemaTicket is the registered UI schema identifier for Helpdesk tickets.
const SchemaTicket = "helpdesk.v1.Ticket"

var _ app.Module = (*Module)(nil)

// Module wires Helpdesk ConnectRPC handlers and UI schemas into kernel/app.
type Module struct {
	svc     *Service
	schemas *uischema.Registry
}

// NewModule constructs the Helpdesk app.Module and registers SchemaTicket in schemas.
func NewModule(svc *Service, schemas *uischema.Registry) (*Module, error) {
	if svc == nil {
		return nil, errors.New("helpdesk: service is required")
	}
	if schemas != nil {
		if _, exists := schemas.Get(SchemaTicket); !exists {
			md := (*helpdeskv1.Ticket)(nil).ProtoReflect().Descriptor()
			if err := schemas.RegisterMessage(SchemaTicket, md, "helpdesk.ticket.list"); err != nil {
				return nil, err
			}
		}
	}
	return &Module{
		svc:     svc,
		schemas: schemas,
	}, nil
}

// Name returns the unique module name for kernel/app lifecycle tracking.
func (m *Module) Name() string {
	return "helpdesk"
}

// RegisterRoutes mounts the Helpdesk TicketService handler onto the ConnectRPC server.
func (m *Module) RegisterRoutes(_ *http.ServeMux, rpc *connect.Server) error {
	if rpc == nil {
		return errors.New("helpdesk: connect server is required")
	}
	helpdeskv1connect.RegisterTicketServiceHandler(rpc, m.svc)
	return nil
}

// Start satisfies app.Module.
func (m *Module) Start(context.Context) error {
	return nil
}

// Stop satisfies app.Module.
func (m *Module) Stop(context.Context) error {
	return nil
}

// DefaultNavItems returns the Cedar-filtered navigation manifest items for Helpdesk.
func DefaultNavItems() []*shellv1.NavItem {
	return []*shellv1.NavItem{
		{
			Id:              "helpdesk-tickets",
			Label:           "Tickets",
			I18NKey:         "helpdesk.nav.tickets",
			Icon:            "ticket",
			Route:           "/view/helpdesk-tickets",
			Module:          "helpdesk",
			RenderMode:      shellv1.RenderMode_RENDER_MODE_SCHEMA,
			SchemaName:      SchemaTicket,
			Order:           10,
			RequiredActions: []string{"helpdesk.ticket.list"},
		},
		{
			Id:              "helpdesk-summary",
			Label:           "Queue Summary",
			I18NKey:         "helpdesk.nav.summary",
			Icon:            "layout-dashboard",
			Route:           "/view/helpdesk-summary",
			Module:          "helpdesk",
			RenderMode:      shellv1.RenderMode_RENDER_MODE_BUILTIN,
			ComponentKey:    "builtins/HelpdeskQueueSummary",
			SchemaName:      SchemaTicket,
			Order:           20,
			RequiredActions: []string{"helpdesk.summary.read"},
		},
		{
			Id:              "helpdesk-fallback",
			Label:           "Legacy Queue (Fallback)",
			I18NKey:         "helpdesk.nav.fallback",
			Icon:            "alert-triangle",
			Route:           "/view/helpdesk-fallback",
			Module:          "helpdesk",
			RenderMode:      shellv1.RenderMode_RENDER_MODE_BUILTIN,
			ComponentKey:    "builtins/MissingHelpdeskWidget",
			SchemaName:      SchemaTicket,
			Order:           30,
			RequiredActions: []string{"helpdesk.ticket.list"},
		},
	}
}

// ActionProbes returns the Helpdesk Cedar actions probed during ShellService.GetManifest.
func ActionProbes() []string {
	return []string{
		"helpdesk.ticket.read",
		"helpdesk.ticket.create",
		"helpdesk.ticket.update",
		"helpdesk.ticket.delete",
		"helpdesk.ticket.comment",
		"helpdesk.ticket.attach",
		"helpdesk.summary.read",
		"helpdesk.ticket.list_all_branches",
	}
}
