package uischema_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	uiv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/ui/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/Setiawan-22/yggdrasil/kernel/uischema"
	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	_ "google.golang.org/protobuf/types/known/timestamppb"
)

func buildTestTicketDescriptor(t *testing.T) protoreflect.MessageDescriptor {
	t.Helper()

	idOpts := &descriptorpb.FieldOptions{}
	proto.SetExtension(idOpts, uiv1.E_Field, &uiv1.FieldUIOptions{
		Label:    "Ticket ID",
		I18NKey:  "ticket.fields.id",
		Widget:   "text",
		Order:    1,
		Group:    "basic",
		Readonly: true,
		Hidden:   true,
		Width:    140,
	})

	titleOpts := &descriptorpb.FieldOptions{}
	proto.SetExtension(titleOpts, uiv1.E_Field, &uiv1.FieldUIOptions{
		Label:       "Title",
		I18NKey:     "ticket.fields.title",
		Widget:      "text",
		Order:       10,
		Group:       "basic",
		Placeholder: "Short summary",
		Width:       280,
		Sortable:    true,
		Filterable:  true,
	})
	proto.SetExtension(titleOpts, validate.E_Field, &validate.FieldRules{
		Required: proto.Bool(true),
	})

	priorityOpts := &descriptorpb.FieldOptions{}
	proto.SetExtension(priorityOpts, uiv1.E_Field, &uiv1.FieldUIOptions{
		Label:      "Priority",
		I18NKey:    "ticket.fields.priority",
		Widget:     "select",
		Order:      20,
		Group:      "classification",
		Width:      120,
		Sortable:   true,
		Filterable: true,
	})
	proto.SetExtension(priorityOpts, validate.E_Field, &validate.FieldRules{
		Required: proto.Bool(true),
		Type: &validate.FieldRules_Enum{
			Enum: &validate.EnumRules{
				DefinedOnly: proto.Bool(true),
				NotIn:       []int32{0},
			},
		},
	})

	costOpts := &descriptorpb.FieldOptions{}
	proto.SetExtension(costOpts, uiv1.E_Field, &uiv1.FieldUIOptions{
		Label:       "Estimated Cost",
		I18NKey:     "ticket.fields.estimated_cost",
		Widget:      "decimal",
		Order:       30,
		Group:       "finance",
		Placeholder: "0.00",
		Width:       150,
		Sortable:    true,
	})

	dueOpts := &descriptorpb.FieldOptions{}
	proto.SetExtension(dueOpts, uiv1.E_Field, &uiv1.FieldUIOptions{
		Label:      "Due At",
		I18NKey:    "ticket.fields.due_at",
		Order:      40,
		Group:      "schedule",
		Required:   true,
		Width:      200,
		Sortable:   true,
		Filterable: true,
	})

	urgentOpts := &descriptorpb.FieldOptions{}
	proto.SetExtension(urgentOpts, uiv1.E_Field, &uiv1.FieldUIOptions{
		Order: -5,
		Group: "classification",
	})

	fdp := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("helpdesk/v1/ticket_test.proto"),
		Package: proto.String("helpdesk.v1"),
		Syntax:  proto.String("proto3"),
		Dependency: []string{
			"buf/validate/validate.proto",
			"google/protobuf/timestamp.proto",
			"ygg/ui/v1/options.proto",
		},
		EnumType: []*descriptorpb.EnumDescriptorProto{
			{
				Name: proto.String("TicketPriority"),
				Value: []*descriptorpb.EnumValueDescriptorProto{
					{Name: proto.String("TICKET_PRIORITY_UNSPECIFIED"), Number: proto.Int32(0)},
					{Name: proto.String("TICKET_PRIORITY_LOW"), Number: proto.Int32(1)},
					{Name: proto.String("TICKET_PRIORITY_HIGH"), Number: proto.Int32(2)},
				},
			},
		},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("Ticket"),
				OneofDecl: []*descriptorpb.OneofDescriptorProto{
					{Name: proto.String("contact_channel")},
					{Name: proto.String("_optional_note")},
				},
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("id"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("id"),
						Options:  idOpts,
					},
					{
						Name:     proto.String("title"),
						Number:   proto.Int32(2),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("title"),
						Options:  titleOpts,
					},
					{
						Name:     proto.String("priority"),
						Number:   proto.Int32(3),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_ENUM.Enum(),
						TypeName: proto.String(".helpdesk.v1.TicketPriority"),
						JsonName: proto.String("priority"),
						Options:  priorityOpts,
					},
					{
						Name:     proto.String("estimated_cost"),
						Number:   proto.Int32(4),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("estimatedCost"),
						Options:  costOpts,
					},
					{
						Name:     proto.String("due_at"),
						Number:   proto.Int32(5),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".google.protobuf.Timestamp"),
						JsonName: proto.String("dueAt"),
						Options:  dueOpts,
					},
					{
						Name:     proto.String("tags"),
						Number:   proto.Int32(6),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("tags"),
					},
					{
						Name:           proto.String("optional_note"),
						Number:         proto.Int32(7),
						Label:          descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:           descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName:       proto.String("optionalNote"),
						OneofIndex:     proto.Int32(1),
						Proto3Optional: proto.Bool(true),
					},
					{
						Name:       proto.String("contact_email"),
						Number:     proto.Int32(8),
						Label:      descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:       descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName:   proto.String("contactEmail"),
						OneofIndex: proto.Int32(0),
					},
					{
						Name:     proto.String("is_urgent"),
						Number:   proto.Int32(9),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
						JsonName: proto.String("isUrgent"),
						Options:  urgentOpts,
					},
				},
			},
		},
	}

	fd, err := protodesc.NewFile(fdp, protoregistry.GlobalFiles)
	if err != nil {
		t.Fatalf("protodesc.NewFile: %v", err)
	}
	md := fd.Messages().ByName("Ticket")
	if md == nil {
		t.Fatal("Ticket descriptor missing")
	}
	return md
}

func TestBuildFormAndGridSchema_FullMetadata(t *testing.T) {
	t.Parallel()

	md := buildTestTicketDescriptor(t)

	form, err := uischema.BuildFormSchema(md)
	if err != nil {
		t.Fatalf("BuildFormSchema failed: %v", err)
	}
	if form.GetName() != "helpdesk.v1.Ticket" {
		t.Fatalf("FormSchema.Name = %q, want helpdesk.v1.Ticket", form.GetName())
	}

	// Expected order: is_urgent (-5), tags/optional_note/contact_email (0, sorted by field number 6,7,8),
	// id (1), title (10), priority (20), estimated_cost (30), due_at (40).
	wantOrder := []string{
		"is_urgent",
		"tags",
		"optional_note",
		"contact_email",
		"id",
		"title",
		"priority",
		"estimated_cost",
		"due_at",
	}
	if len(form.GetFields()) != len(wantOrder) {
		t.Fatalf("len(fields) = %d, want %d", len(form.GetFields()), len(wantOrder))
	}
	byName := make(map[string]*uiv1.FieldSchema, len(wantOrder))
	for i, f := range form.GetFields() {
		if f.GetName() != wantOrder[i] {
			t.Fatalf("form field[%d] = %q, want %q", i, f.GetName(), wantOrder[i])
		}
		byName[f.GetName()] = f
	}

	title := byName["title"]
	if !title.GetRequired() || title.GetWidth() != 280 || !title.GetSortable() || !title.GetFilterable() ||
		title.GetPlaceholder() != "Short summary" || title.GetI18NKey() != "ticket.fields.title" {
		t.Fatalf("title metadata mismatch: %+v", title)
	}

	idField := byName["id"]
	if !idField.GetReadonly() || !idField.GetHidden() || idField.GetGroup() != "basic" || idField.GetWidth() != 140 {
		t.Fatalf("id metadata mismatch: %+v", idField)
	}

	priority := byName["priority"]
	if priority.GetProtoType() != "enum" || !priority.GetRequired() || len(priority.GetEnumOptions()) != 2 {
		t.Fatalf("priority metadata mismatch: %+v", priority)
	}
	if priority.GetEnumOptions()[0].GetValue() != "TICKET_PRIORITY_LOW" ||
		priority.GetEnumOptions()[0].GetLabel() != "Low" ||
		priority.GetEnumOptions()[0].GetI18NKey() != "enum.ticketpriority.low" ||
		priority.GetEnumOptions()[0].GetNumber() != 1 {
		t.Fatalf("unexpected first enum option: %+v", priority.GetEnumOptions()[0])
	}

	cost := byName["estimated_cost"]
	if cost.GetProtoType() != "decimal" || cost.GetWidget() != "decimal" || cost.GetJsonName() != "estimatedCost" ||
		!cost.GetSortable() || cost.GetFilterable() || cost.GetWidth() != 150 {
		t.Fatalf("estimated_cost mismatch: %+v", cost)
	}

	due := byName["due_at"]
	if due.GetProtoType() != "timestamp" || due.GetWidget() != "datetime" || !due.GetRequired() ||
		due.GetWidth() != 200 || !due.GetSortable() || !due.GetFilterable() {
		t.Fatalf("due_at mismatch: %+v", due)
	}

	tags := byName["tags"]
	if !tags.GetRepeated() || tags.GetOptional() || tags.GetOneof() != "" || tags.GetGroup() != "general" {
		t.Fatalf("tags mismatch: %+v", tags)
	}

	optNote := byName["optional_note"]
	if !optNote.GetOptional() || optNote.GetOneof() != "" {
		t.Fatalf("optional_note synthetic oneof mismatch: %+v", optNote)
	}

	emailContact := byName["contact_email"]
	if emailContact.GetOneof() != "contact_channel" || emailContact.GetOptional() {
		t.Fatalf("contact_email non-synthetic oneof mismatch: %+v", emailContact)
	}

	grid, err := uischema.BuildGridSchema(md)
	if err != nil {
		t.Fatalf("BuildGridSchema failed: %v", err)
	}
	if grid.GetName() != "helpdesk.v1.Ticket" {
		t.Fatalf("GridSchema.Name = %q", grid.GetName())
	}
	if len(grid.GetColumns()) != len(wantOrder) {
		t.Fatalf("len(columns) = %d, want %d", len(grid.GetColumns()), len(wantOrder))
	}
	for i, col := range grid.GetColumns() {
		if col.GetName() != wantOrder[i] {
			t.Fatalf("grid column[%d] = %q, want %q", i, col.GetName(), wantOrder[i])
		}
	}
	if grid.GetColumns()[5].GetName() != "title" || grid.GetColumns()[5].GetWidth() != 280 ||
		!grid.GetColumns()[5].GetSortable() || !grid.GetColumns()[5].GetFilterable() {
		t.Fatalf("grid title column mismatch: %+v", grid.GetColumns()[5])
	}
}

func TestBuildAndExportErrorsAndDeterminism(t *testing.T) {
	t.Parallel()

	if _, err := uischema.BuildFormSchema(nil); err == nil {
		t.Fatal("expected error for BuildFormSchema(nil)")
	}
	if _, err := uischema.BuildGridSchema(nil); err == nil {
		t.Fatal("expected error for BuildGridSchema(nil)")
	}
	if _, err := uischema.ExportFormJSON(nil); err == nil {
		t.Fatal("expected error for ExportFormJSON(nil)")
	}
	if _, err := uischema.ExportGridJSON(nil); err == nil {
		t.Fatal("expected error for ExportGridJSON(nil)")
	}

	md := buildTestTicketDescriptor(t)
	form, err := uischema.BuildFormSchema(md)
	if err != nil {
		t.Fatalf("BuildFormSchema: %v", err)
	}
	grid, err := uischema.BuildGridSchema(md)
	if err != nil {
		t.Fatalf("BuildGridSchema: %v", err)
	}

	firstForm, err := uischema.ExportFormJSON(form)
	if err != nil {
		t.Fatalf("ExportFormJSON: %v", err)
	}
	firstGrid, err := uischema.ExportGridJSON(grid)
	if err != nil {
		t.Fatalf("ExportGridJSON: %v", err)
	}

	// Verify camelCase keys matching @bufbuild/protobuf fromJson.
	var decodedForm map[string]any
	if err := json.Unmarshal(firstForm, &decodedForm); err != nil {
		t.Fatalf("unmarshal form json: %v", err)
	}
	if !bytes.Contains(firstForm, []byte(`"jsonName"`)) || !bytes.Contains(firstForm, []byte(`"enumOptions"`)) {
		t.Fatalf("expected camelCase keys in ExportFormJSON: %s", firstForm)
	}
	var roundTripForm uiv1.FormSchema
	if err := protojson.Unmarshal(firstForm, &roundTripForm); err != nil {
		t.Fatalf("protojson roundtrip FormSchema failed: %v", err)
	}
	var roundTripGrid uiv1.GridSchema
	if err := protojson.Unmarshal(firstGrid, &roundTripGrid); err != nil {
		t.Fatalf("protojson roundtrip GridSchema failed: %v", err)
	}

	for i := 0; i < 20; i++ {
		fBytes, err := uischema.ExportFormJSON(form)
		if err != nil {
			t.Fatalf("ExportFormJSON iter %d: %v", i, err)
		}
		gBytes, err := uischema.ExportGridJSON(grid)
		if err != nil {
			t.Fatalf("ExportGridJSON iter %d: %v", i, err)
		}
		if !bytes.Equal(firstForm, fBytes) {
			t.Fatalf("non-deterministic ExportFormJSON on iter %d", i)
		}
		if !bytes.Equal(firstGrid, gBytes) {
			t.Fatalf("non-deterministic ExportGridJSON on iter %d", i)
		}
	}
}

func TestRegistryAndHandler_CedarAuthz404AndETag304(t *testing.T) {
	t.Parallel()

	md := buildTestTicketDescriptor(t)
	reg := uischema.NewRegistry()

	for _, badName := range []string{"", " ", "../ticket", "helpdesk/ticket", "bad schema"} {
		if err := reg.RegisterMessage(badName, md, ""); err == nil {
			t.Fatalf("expected error registering invalid schema name %q", badName)
		}
	}
	if err := reg.RegisterMessage("helpdesk.v1.Ticket", nil, ""); err == nil {
		t.Fatal("expected error registering nil descriptor")
	}

	if err := reg.RegisterMessage("helpdesk.v1.Ticket", md, ""); err != nil {
		t.Fatalf("RegisterMessage(Ticket): %v", err)
	}
	if err := reg.RegisterMessage("helpdesk.v1.Ticket", md, ""); err == nil {
		t.Fatal("expected duplicate registration error")
	}
	if err := reg.RegisterMessage("helpdesk.v1.AdminTicket", md, "admin.schema.read"); err != nil {
		t.Fatalf("RegisterMessage(AdminTicket): %v", err)
	}

	if got := reg.Names(); !slices.Equal(got, []string{"helpdesk.v1.AdminTicket", "helpdesk.v1.Ticket"}) {
		t.Fatalf("Names() = %v", got)
	}

	entry, ok := reg.Get("helpdesk.v1.Ticket")
	if !ok {
		t.Fatal("Get(helpdesk.v1.Ticket) returned false")
	}
	if entry.RequiredAction != "shell.manifest.read" || entry.ETag == "" {
		t.Fatalf("unexpected entry: action=%q etag=%q", entry.RequiredAction, entry.ETag)
	}
	// Mutating returned Form must not affect Registry internal copy.
	entry.Form.Name = "mutated"
	entry2, _ := reg.Get("helpdesk.v1.Ticket")
	if entry2.Form.GetName() != "helpdesk.v1.Ticket" {
		t.Fatal("registry entry mutated via Get()")
	}

	cedarEng, err := iam.NewCedarEngine(iam.DefaultCorePolicies(), iam.WithCoreSchema())
	if err != nil {
		t.Fatalf("NewCedarEngine: %v", err)
	}
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	mux := http.NewServeMux()
	mux.Handle("GET /api/ui/schemas/{name}", reg.Handler(cedarEng, logger))

	// 1. Unauthenticated -> 401 errcontract JSON.
	rec401 := httptest.NewRecorder()
	req401 := httptest.NewRequest(http.MethodGet, "/api/ui/schemas/helpdesk.v1.Ticket", nil)
	req401 = req401.WithContext(obs.WithTraceID(req401.Context(), "trace-401"))
	mux.ServeHTTP(rec401, req401)
	if rec401.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", rec401.Code)
	}
	var errBody map[string]any
	if err := json.Unmarshal(rec401.Body.Bytes(), &errBody); err != nil {
		t.Fatalf("unmarshal 401 body: %v", err)
	}
	if errBody["code"] != "UNAUTHENTICATED" || errBody["i18n_key"] != "err.iam.unauthenticated" || errBody["trace_id"] != "trace-401" {
		t.Fatalf("unexpected 401 errcontract body: %v", errBody)
	}

	tenantID, _ := uuid.NewV7()
	userID, _ := uuid.NewV7()
	authedPrincipal := iam.Principal{
		UserID:        userID,
		TenantID:      tenantID,
		PrincipalType: txmanager.PrincipalUser,
		Roles:         []string{"operator"},
		Authenticated: true,
		AuthMethod:    iam.AuthMethodJWT,
	}

	// 2. Unknown schema -> 404 errcontract JSON.
	rec404 := httptest.NewRecorder()
	req404 := httptest.NewRequest(http.MethodGet, "/api/ui/schemas/unknown.Schema", nil)
	req404 = req404.WithContext(iam.WithPrincipal(obs.WithTraceID(req404.Context(), "trace-404"), authedPrincipal))
	mux.ServeHTTP(rec404, req404)
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("unknown schema status = %d, want 404", rec404.Code)
	}
	errBody = nil
	_ = json.Unmarshal(rec404.Body.Bytes(), &errBody)
	if errBody["code"] != "NOT_FOUND" {
		t.Fatalf("unexpected 404 errcontract body: %v", errBody)
	}

	// 3. Denied by Cedar (custom action not permitted) -> 403 errcontract JSON.
	rec403 := httptest.NewRecorder()
	req403 := httptest.NewRequest(http.MethodGet, "/api/ui/schemas/helpdesk.v1.AdminTicket", nil)
	req403 = req403.WithContext(iam.WithPrincipal(obs.WithTraceID(req403.Context(), "trace-403"), authedPrincipal))
	mux.ServeHTTP(rec403, req403)
	if rec403.Code != http.StatusForbidden {
		t.Fatalf("forbidden status = %d, want 403", rec403.Code)
	}
	errBody = nil
	_ = json.Unmarshal(rec403.Body.Bytes(), &errBody)
	if errBody["code"] != "PERMISSION_DENIED" || errBody["i18n_key"] != "err.iam.permission_denied" {
		t.Fatalf("unexpected 403 errcontract body: %v", errBody)
	}

	// 4. Denied by Cedar when user has no active tenant -> 403 fail-closed.
	noTenantPrincipal := authedPrincipal
	noTenantPrincipal.TenantID = uuid.Nil
	recNoTenant := httptest.NewRecorder()
	reqNoTenant := httptest.NewRequest(http.MethodGet, "/api/ui/schemas/helpdesk.v1.Ticket", nil)
	reqNoTenant = reqNoTenant.WithContext(iam.WithPrincipal(reqNoTenant.Context(), noTenantPrincipal))
	mux.ServeHTTP(recNoTenant, reqNoTenant)
	if recNoTenant.Code != http.StatusForbidden {
		t.Fatalf("no-tenant status = %d, want 403", recNoTenant.Code)
	}

	// 5. Authorized 200 OK -> bundle JSON + ETag + Cache-Control.
	rec200 := httptest.NewRecorder()
	req200 := httptest.NewRequest(http.MethodGet, "/api/ui/schemas/helpdesk.v1.Ticket", nil)
	req200 = req200.WithContext(iam.WithPrincipal(req200.Context(), authedPrincipal))
	mux.ServeHTTP(rec200, req200)
	if rec200.Code != http.StatusOK {
		t.Fatalf("authorized status = %d, want 200 (%s)", rec200.Code, rec200.Body.String())
	}
	etag := rec200.Header().Get("ETag")
	if etag == "" || etag != entry.ETag {
		t.Fatalf("ETag header = %q, want %q", etag, entry.ETag)
	}
	if cc := rec200.Header().Get("Cache-Control"); cc != "private, no-cache" {
		t.Fatalf("Cache-Control = %q, want private, no-cache", cc)
	}
	var bundle struct {
		Name string          `json:"name"`
		ETag string          `json:"etag"`
		Form json.RawMessage `json:"form"`
		Grid json.RawMessage `json:"grid"`
	}
	if err := json.Unmarshal(rec200.Body.Bytes(), &bundle); err != nil {
		t.Fatalf("unmarshal 200 bundle: %v", err)
	}
	if bundle.Name != "helpdesk.v1.Ticket" || bundle.ETag != etag || len(bundle.Form) == 0 || len(bundle.Grid) == 0 {
		t.Fatalf("incomplete bundle: %+v", bundle)
	}

	// 6. ETag 304 Not Modified (exact and weak).
	for _, inm := range []string{etag, `"other", ` + etag, `W/` + etag} {
		rec304 := httptest.NewRecorder()
		req304 := httptest.NewRequest(http.MethodGet, "/api/ui/schemas/helpdesk.v1.Ticket", nil)
		req304.Header.Set("If-None-Match", inm)
		req304 = req304.WithContext(iam.WithPrincipal(req304.Context(), authedPrincipal))
		mux.ServeHTTP(rec304, req304)
		if rec304.Code != http.StatusNotModified {
			t.Fatalf("If-None-Match=%q status = %d, want 304", inm, rec304.Code)
		}
		if rec304.Body.Len() != 0 {
			t.Fatalf("304 response must have empty body, got %d bytes", rec304.Body.Len())
		}
	}

	// 7. Concurrent access under -race.
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/ui/schemas/helpdesk.v1.Ticket", nil)
			req = req.WithContext(iam.WithPrincipal(req.Context(), authedPrincipal))
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent GET status = %d", rec.Code)
			}
			_ = reg.Names()
			_, _ = reg.Get("helpdesk.v1.Ticket")
		}()
	}
	wg.Wait()
}
