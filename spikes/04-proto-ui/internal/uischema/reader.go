package uischema

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"buf.build/go/protovalidate"
	uiv1 "github.com/yggdrasil/spikes/04-proto-ui/gen/go/ygg/ui/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// BuildFormSchema inspects a Protobuf MessageDescriptor and extracts UI metadata
// from (ygg.ui.v1.field) extensions and buf.validate rules, sorted by (order, number).
func BuildFormSchema(md protoreflect.MessageDescriptor) (*uiv1.FormSchema, error) {
	if md == nil {
		return nil, errors.New("message descriptor is nil")
	}

	fieldsDesc := md.Fields()
	fields := make([]*uiv1.FieldSchema, 0, fieldsDesc.Len())

	for i := 0; i < fieldsDesc.Len(); i++ {
		fd := fieldsDesc.Get(i)
		fieldSchema, err := buildFieldSchema(fd)
		if err != nil {
			return nil, fmt.Errorf("build schema for field %q: %w", fd.Name(), err)
		}
		fields = append(fields, fieldSchema)
	}

	slices.SortFunc(fields, func(a, b *uiv1.FieldSchema) int {
		if c := cmp.Compare(a.GetOrder(), b.GetOrder()); c != 0 {
			return c
		}
		return cmp.Compare(a.GetNumber(), b.GetNumber())
	})

	return &uiv1.FormSchema{
		Name:   string(md.FullName()),
		Fields: fields,
	}, nil
}

// ExportJSON marshals a FormSchema into deterministic protojson bytes using proto snake_case names.
func ExportJSON(schema *uiv1.FormSchema) ([]byte, error) {
	if schema == nil {
		return nil, errors.New("form schema is nil")
	}
	return protojson.MarshalOptions{
		Multiline:     true,
		Indent:        "  ",
		UseProtoNames: true,
	}.Marshal(schema)
}

func buildFieldSchema(fd protoreflect.FieldDescriptor) (*uiv1.FieldSchema, error) {
	var uiOpts *uiv1.FieldUIOptions
	if proto.HasExtension(fd.Options(), uiv1.E_Field) {
		ext := proto.GetExtension(fd.Options(), uiv1.E_Field)
		opts, ok := ext.(*uiv1.FieldUIOptions)
		if !ok {
			return nil, fmt.Errorf("unexpected extension type %T", ext)
		}
		uiOpts = opts
	}

	rules, err := protovalidate.ResolveFieldRules(fd)
	if err != nil {
		return nil, fmt.Errorf("resolve validation rules: %w", err)
	}

	protoType := resolveProtoType(fd, uiOpts)
	label := uiOpts.GetLabel()
	if label == "" {
		label = humanizeIdentifier(string(fd.Name()))
	}

	widget := uiOpts.GetWidget()
	if widget == "" {
		widget = defaultWidget(protoType)
	}

	group := uiOpts.GetGroup()
	if group == "" {
		group = "general"
	}

	required := uiOpts.GetRequired()
	if !required && rules != nil && rules.GetRequired() {
		required = true
	}

	var oneofName string
	if co := fd.ContainingOneof(); co != nil && !co.IsSynthetic() {
		oneofName = string(co.Name())
	}

	return &uiv1.FieldSchema{
		Name:        string(fd.Name()),
		JsonName:    fd.JSONName(),
		Number:      int32(fd.Number()),
		ProtoType:   protoType,
		Label:       label,
		I18NKey:     uiOpts.GetI18NKey(),
		Widget:      widget,
		Order:       uiOpts.GetOrder(),
		Group:       group,
		Readonly:    uiOpts.GetReadonly(),
		Hidden:      uiOpts.GetHidden(),
		Placeholder: uiOpts.GetPlaceholder(),
		Required:    required,
		Optional:    fd.HasOptionalKeyword(),
		Repeated:    fd.Cardinality() == protoreflect.Repeated,
		Oneof:       oneofName,
		EnumOptions: buildEnumOptions(fd, rules),
	}, nil
}

func resolveProtoType(fd protoreflect.FieldDescriptor, uiOpts *uiv1.FieldUIOptions) string {
	if uiOpts != nil && uiOpts.GetWidget() == "decimal" {
		return "decimal"
	}
	if fd.Kind() == protoreflect.MessageKind && fd.Message().FullName() == "google.protobuf.Timestamp" {
		return "timestamp"
	}
	switch fd.Kind() {
	case protoreflect.StringKind:
		return "string"
	case protoreflect.BoolKind:
		return "bool"
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		return "int32"
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return "int64"
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		return "uint32"
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return "uint64"
	case protoreflect.FloatKind, protoreflect.DoubleKind:
		return "double"
	case protoreflect.EnumKind:
		return "enum"
	case protoreflect.MessageKind:
		return string(fd.Message().FullName())
	default:
		return fd.Kind().String()
	}
}

func defaultWidget(protoType string) string {
	switch protoType {
	case "enum":
		return "select"
	case "bool":
		return "switch"
	case "timestamp":
		return "datetime"
	case "int32", "int64", "uint32", "uint64", "double":
		return "number"
	default:
		return "text"
	}
}

func buildEnumOptions(fd protoreflect.FieldDescriptor, rules *validate.FieldRules) []*uiv1.EnumOption {
	if fd.Kind() != protoreflect.EnumKind {
		return nil
	}

	disallowed := make(map[int32]struct{})
	if rules != nil && rules.GetEnum() != nil {
		for _, n := range rules.GetEnum().GetNotIn() {
			disallowed[n] = struct{}{}
		}
	}

	enumDesc := fd.Enum()
	prefix := camelToUpperSnake(string(enumDesc.Name())) + "_"
	values := enumDesc.Values()
	opts := make([]*uiv1.EnumOption, 0, values.Len())

	for i := 0; i < values.Len(); i++ {
		ev := values.Get(i)
		num := int32(ev.Number())
		if _, skip := disallowed[num]; skip {
			continue
		}
		rawName := string(ev.Name())
		trimmed := strings.TrimPrefix(rawName, prefix)
		opts = append(opts, &uiv1.EnumOption{
			Value:   rawName,
			Label:   humanizeIdentifier(strings.ToLower(trimmed)),
			I18NKey: fmt.Sprintf("enum.%s.%s", strings.ToLower(string(enumDesc.Name())), strings.ToLower(trimmed)),
			Number:  num,
		})
	}
	return opts
}

func humanizeIdentifier(s string) string {
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == '_' || r == '-'
	})
	for i, part := range parts {
		if part == "" {
			continue
		}
		parts[i] = strings.ToUpper(part[:1]) + strings.ToLower(part[1:])
	}
	return strings.Join(parts, " ")
}

func camelToUpperSnake(s string) string {
	var b strings.Builder
	for i, r := range s {
		if i > 0 && r >= 'A' && r <= 'Z' {
			b.WriteByte('_')
		}
		b.WriteRune(r)
	}
	return strings.ToUpper(b.String())
}
