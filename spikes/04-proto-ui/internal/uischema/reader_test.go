package uischema_test

import (
	"encoding/json"
	"testing"

	demov1 "github.com/yggdrasil/spikes/04-proto-ui/gen/go/demo/v1"
	uiv1 "github.com/yggdrasil/spikes/04-proto-ui/gen/go/ygg/ui/v1"
	"github.com/yggdrasil/spikes/04-proto-ui/internal/uischema"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
)

func TestBuildFormSchema_Ticket(t *testing.T) {
	schema, err := uischema.BuildFormSchema((&demov1.Ticket{}).ProtoReflect().Descriptor())
	if err != nil {
		t.Fatalf("BuildFormSchema returned unexpected error: %v", err)
	}

	if schema.GetName() != "demo.v1.Ticket" {
		t.Fatalf("expected schema name demo.v1.Ticket, got %q", schema.GetName())
	}

	fields := schema.GetFields()
	if len(fields) != 8 {
		t.Fatalf("expected 8 fields on Ticket, got %d", len(fields))
	}

	expectedOrder := []string{
		"id",
		"title",
		"description",
		"priority",
		"is_escalated",
		"estimated_hours",
		"estimated_cost",
		"due_at",
	}
	byName := make(map[string]*uiv1.FieldSchema, len(fields))
	for i, f := range fields {
		if f.GetName() != expectedOrder[i] {
			t.Errorf("field[%d] = %q, want %q (order=%d)", i, f.GetName(), expectedOrder[i], f.GetOrder())
		}
		byName[f.GetName()] = f
	}

	idField := byName["id"]
	if !idField.GetReadonly() || !idField.GetHidden() || idField.GetGroup() != "basic" {
		t.Errorf("id field metadata mismatch: readonly=%v hidden=%v group=%q", idField.GetReadonly(), idField.GetHidden(), idField.GetGroup())
	}

	titleField := byName["title"]
	if !titleField.GetRequired() || titleField.GetLabel() != "Title" || titleField.GetWidget() != "text" {
		t.Errorf("title field metadata mismatch: %+v", titleField)
	}

	priorityField := byName["priority"]
	if priorityField.GetProtoType() != "enum" || priorityField.GetGroup() != "classification" {
		t.Errorf("priority field mismatch: type=%q group=%q", priorityField.GetProtoType(), priorityField.GetGroup())
	}
	if len(priorityField.GetEnumOptions()) != 4 {
		t.Fatalf("expected 4 enum options (UNSPECIFIED excluded by not_in:[0]), got %d", len(priorityField.GetEnumOptions()))
	}
	if priorityField.GetEnumOptions()[0].GetValue() != "TICKET_PRIORITY_LOW" || priorityField.GetEnumOptions()[0].GetLabel() != "Low" {
		t.Errorf("unexpected first enum option: %+v", priorityField.GetEnumOptions()[0])
	}

	costField := byName["estimated_cost"]
	if costField.GetProtoType() != "decimal" || costField.GetJsonName() != "estimatedCost" {
		t.Errorf("estimated_cost mismatch: protoType=%q jsonName=%q", costField.GetProtoType(), costField.GetJsonName())
	}

	dueField := byName["due_at"]
	if dueField.GetProtoType() != "timestamp" || !dueField.GetRequired() || dueField.GetWidget() != "datetime" {
		t.Errorf("due_at mismatch: %+v", dueField)
	}
}

func TestBuildFormSchema_NilDescriptor(t *testing.T) {
	if _, err := uischema.BuildFormSchema(nil); err == nil {
		t.Fatal("expected error for nil descriptor")
	}
}

func TestExportJSON(t *testing.T) {
	schema, err := uischema.BuildFormSchema((&demov1.Ticket{}).ProtoReflect().Descriptor())
	if err != nil {
		t.Fatalf("BuildFormSchema: %v", err)
	}
	raw, err := uischema.ExportJSON(schema)
	if err != nil {
		t.Fatalf("ExportJSON: %v", err)
	}

	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("ExportJSON produced invalid JSON: %v", err)
	}
	if decoded["name"] != "demo.v1.Ticket" {
		t.Fatalf("expected decoded name demo.v1.Ticket, got %v", decoded["name"])
	}
}

func TestBuildFormSchema_SyntheticDescriptor(t *testing.T) {
	negOrderOpts := &descriptorpb.FieldOptions{}
	proto.SetExtension(negOrderOpts, uiv1.E_Field, &uiv1.FieldUIOptions{
		Order: -10,
		Group: "priority_group",
	})

	fdp := &descriptorpb.FileDescriptorProto{
		Name:       proto.String("synthetic/v1/record.proto"),
		Package:    proto.String("synthetic.v1"),
		Syntax:     proto.String("proto3"),
		Dependency: []string{"ygg/ui/v1/options.proto"},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("SyntheticRecord"),
				OneofDecl: []*descriptorpb.OneofDescriptorProto{
					{Name: proto.String("contact_method")},
					{Name: proto.String("_optional_note")},
				},
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:       proto.String("email_contact"),
						Number:     proto.Int32(4),
						Label:      descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:       descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName:   proto.String("emailContact"),
						OneofIndex: proto.Int32(0),
					},
					{
						Name:     proto.String("tags"),
						Number:   proto.Int32(2),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("tags"),
					},
					{
						Name:           proto.String("optional_note"),
						Number:         proto.Int32(3),
						Label:          descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:           descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName:       proto.String("optionalNote"),
						OneofIndex:     proto.Int32(1),
						Proto3Optional: proto.Bool(true),
					},
					{
						Name:     proto.String("urgent_flag"),
						Number:   proto.Int32(5),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_BOOL.Enum(),
						JsonName: proto.String("urgentFlag"),
						Options:  negOrderOpts,
					},
				},
			},
		},
	}

	fd, err := protodesc.NewFile(fdp, protoregistry.GlobalFiles)
	if err != nil {
		t.Fatalf("protodesc.NewFile: %v", err)
	}
	md := fd.Messages().ByName("SyntheticRecord")
	if md == nil {
		t.Fatal("SyntheticRecord descriptor not found")
	}

	schema, err := uischema.BuildFormSchema(md)
	if err != nil {
		t.Fatalf("BuildFormSchema(synthetic): %v", err)
	}
	if schema.GetName() != "synthetic.v1.SyntheticRecord" {
		t.Fatalf("expected schema name synthetic.v1.SyntheticRecord, got %q", schema.GetName())
	}

	fields := schema.GetFields()
	if len(fields) != 4 {
		t.Fatalf("expected 4 fields, got %d", len(fields))
	}

	// Expected order: urgent_flag (order=-10), then tied order=0 sorted by field number (2, 3, 4).
	wantOrder := []string{"urgent_flag", "tags", "optional_note", "email_contact"}
	byName := make(map[string]*uiv1.FieldSchema, len(fields))
	for i, f := range fields {
		if f.GetName() != wantOrder[i] {
			t.Errorf("field[%d] = %q (order=%d, number=%d), want %q", i, f.GetName(), f.GetOrder(), f.GetNumber(), wantOrder[i])
		}
		byName[f.GetName()] = f
	}

	urgent := byName["urgent_flag"]
	if urgent.GetOrder() != -10 || urgent.GetGroup() != "priority_group" || urgent.GetWidget() != "switch" || urgent.GetLabel() != "Urgent Flag" {
		t.Errorf("urgent_flag defaults mismatch: %+v", urgent)
	}

	tags := byName["tags"]
	if !tags.GetRepeated() || tags.GetOptional() || tags.GetOneof() != "" || tags.GetGroup() != "general" || tags.GetWidget() != "text" || tags.GetLabel() != "Tags" {
		t.Errorf("tags defaults mismatch: %+v", tags)
	}

	optNote := byName["optional_note"]
	if !optNote.GetOptional() || optNote.GetRepeated() || optNote.GetOneof() != "" || optNote.GetLabel() != "Optional Note" {
		t.Errorf("optional_note synthetic oneof mismatch: %+v", optNote)
	}

	email := byName["email_contact"]
	if email.GetOneof() != "contact_method" || email.GetOptional() || email.GetRepeated() || email.GetLabel() != "Email Contact" {
		t.Errorf("email_contact explicit oneof mismatch: %+v", email)
	}
}
