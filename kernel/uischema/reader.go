// Package uischema extracts UI form and grid metadata from Protobuf message
// descriptors and serves Cedar-authorized, ETag-cached schema bundles over HTTP.
package uischema

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"buf.build/go/protovalidate"
	uiv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/ui/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type fieldMetadata struct {
	name        string
	jsonName    string
	number      int32
	protoType   string
	label       string
	i18nKey     string
	widget      string
	order       int32
	group       string
	readonly    bool
	hidden      bool
	placeholder string
	required    bool
	optional    bool
	repeated    bool
	oneof       string
	width       int32
	sortable    bool
	filterable  bool
	rules       *validate.FieldRules
}

// BuildFormSchema inspects a Protobuf MessageDescriptor and extracts FormSchema
// metadata from ygg.ui.v1.field options and buf.validate rules, sorted by (order, number).
func BuildFormSchema(md protoreflect.MessageDescriptor) (*uiv1.FormSchema, error) {
	if md == nil {
		return nil, errors.New("uischema: message descriptor is nil")
	}

	fieldsDesc := md.Fields()
	fields := make([]*uiv1.FieldSchema, 0, fieldsDesc.Len())

	for i := 0; i < fieldsDesc.Len(); i++ {
		fd := fieldsDesc.Get(i)
		meta, err := extractFieldMetadata(fd)
		if err != nil {
			return nil, fmt.Errorf("uischema: build form schema for field %q: %w", fd.Name(), err)
		}
		fields = append(fields, &uiv1.FieldSchema{
			Name:        meta.name,
			JsonName:    meta.jsonName,
			Number:      meta.number,
			ProtoType:   meta.protoType,
			Label:       meta.label,
			I18NKey:     meta.i18nKey,
			Widget:      meta.widget,
			Order:       meta.order,
			Group:       meta.group,
			Readonly:    meta.readonly,
			Hidden:      meta.hidden,
			Placeholder: meta.placeholder,
			Required:    meta.required,
			Optional:    meta.optional,
			Repeated:    meta.repeated,
			Oneof:       meta.oneof,
			EnumOptions: buildEnumOptions(fd, meta.rules),
			Width:       meta.width,
			Sortable:    meta.sortable,
			Filterable:  meta.filterable,
		})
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

// BuildGridSchema inspects a Protobuf MessageDescriptor and extracts GridSchema
// column metadata sorted by (order, field_number).
func BuildGridSchema(md protoreflect.MessageDescriptor) (*uiv1.GridSchema, error) {
	if md == nil {
		return nil, errors.New("uischema: message descriptor is nil")
	}

	type orderedCol struct {
		col    *uiv1.GridColumnSchema
		number int32
	}

	fieldsDesc := md.Fields()
	items := make([]orderedCol, 0, fieldsDesc.Len())

	for i := 0; i < fieldsDesc.Len(); i++ {
		fd := fieldsDesc.Get(i)
		meta, err := extractFieldMetadata(fd)
		if err != nil {
			return nil, fmt.Errorf("uischema: build grid schema for field %q: %w", fd.Name(), err)
		}
		items = append(items, orderedCol{
			col: &uiv1.GridColumnSchema{
				Name:       meta.name,
				JsonName:   meta.jsonName,
				ProtoType:  meta.protoType,
				Label:      meta.label,
				I18NKey:    meta.i18nKey,
				Widget:     meta.widget,
				Order:      meta.order,
				Width:      meta.width,
				Sortable:   meta.sortable,
				Filterable: meta.filterable,
				Hidden:     meta.hidden,
			},
			number: meta.number,
		})
	}

	slices.SortFunc(items, func(a, b orderedCol) int {
		if c := cmp.Compare(a.col.GetOrder(), b.col.GetOrder()); c != 0 {
			return c
		}
		return cmp.Compare(a.number, b.number)
	})

	columns := make([]*uiv1.GridColumnSchema, len(items))
	for i, it := range items {
		columns[i] = it.col
	}

	return &uiv1.GridSchema{
		Name:    string(md.FullName()),
		Columns: columns,
	}, nil
}

// ExportFormJSON marshals FormSchema into deterministic camelCase protojson bytes
// matching @bufbuild/protobuf fromJson.
func ExportFormJSON(schema *uiv1.FormSchema) ([]byte, error) {
	if schema == nil {
		return nil, errors.New("uischema: form schema is nil")
	}
	return marshalDeterministicProtoJSON(schema)
}

// ExportGridJSON marshals GridSchema into deterministic camelCase protojson bytes
// matching @bufbuild/protobuf fromJson.
func ExportGridJSON(schema *uiv1.GridSchema) ([]byte, error) {
	if schema == nil {
		return nil, errors.New("uischema: grid schema is nil")
	}
	return marshalDeterministicProtoJSON(schema)
}

func marshalDeterministicProtoJSON(msg proto.Message) ([]byte, error) {
	raw, err := protojson.MarshalOptions{
		UseProtoNames: false,
	}.Marshal(msg)
	if err != nil {
		return nil, fmt.Errorf("uischema: marshal protojson: %w", err)
	}
	// Strip insignificant whitespace so google.golang.org/protobuf's randomized
	// separator spacing cannot affect deterministic JSON output or ETags.
	var buf bytes.Buffer
	buf.Grow(len(raw))
	if err := json.Compact(&buf, raw); err != nil {
		return nil, fmt.Errorf("uischema: compact protojson: %w", err)
	}
	return buf.Bytes(), nil
}

func extractFieldMetadata(fd protoreflect.FieldDescriptor) (fieldMetadata, error) {
	var uiOpts *uiv1.FieldUIOptions
	if proto.HasExtension(fd.Options(), uiv1.E_Field) {
		ext := proto.GetExtension(fd.Options(), uiv1.E_Field)
		opts, ok := ext.(*uiv1.FieldUIOptions)
		if !ok {
			return fieldMetadata{}, fmt.Errorf("unexpected extension type %T", ext)
		}
		uiOpts = opts
	}

	rules, err := protovalidate.ResolveFieldRules(fd)
	if err != nil {
		return fieldMetadata{}, fmt.Errorf("resolve validation rules: %w", err)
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

	return fieldMetadata{
		name:        string(fd.Name()),
		jsonName:    fd.JSONName(),
		number:      int32(fd.Number()),
		protoType:   protoType,
		label:       label,
		i18nKey:     uiOpts.GetI18NKey(),
		widget:      widget,
		order:       uiOpts.GetOrder(),
		group:       group,
		readonly:    uiOpts.GetReadonly(),
		hidden:      uiOpts.GetHidden(),
		placeholder: uiOpts.GetPlaceholder(),
		required:    required,
		optional:    fd.HasOptionalKeyword(),
		repeated:    fd.IsList(),
		oneof:       oneofName,
		width:       uiOpts.GetWidth(),
		sortable:    uiOpts.GetSortable(),
		filterable:  uiOpts.GetFilterable(),
		rules:       rules,
	}, nil
}

func resolveProtoType(fd protoreflect.FieldDescriptor, uiOpts *uiv1.FieldUIOptions) string {
	if uiOpts != nil && uiOpts.GetWidget() == "decimal" {
		return "decimal"
	}
	if fd.IsMap() {
		return "map"
	}
	if fd.Kind() == protoreflect.MessageKind && fd.Message().FullName() == "google.protobuf.Timestamp" {
		return "timestamp"
	}
	switch fd.Kind() {
	case protoreflect.StringKind:
		return "string"
	case protoreflect.BoolKind:
		return "bool"
	case protoreflect.BytesKind:
		return "bytes"
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		return "int32"
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return "int64"
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		return "uint32"
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return "uint64"
	case protoreflect.FloatKind:
		return "float"
	case protoreflect.DoubleKind:
		return "double"
	case protoreflect.EnumKind:
		return "enum"
	case protoreflect.MessageKind, protoreflect.GroupKind:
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
	case "int32", "int64", "uint32", "uint64", "float", "double":
		return "number"
	default:
		return "text"
	}
}

func buildEnumOptions(fd protoreflect.FieldDescriptor, rules *validate.FieldRules) []*uiv1.EnumOption {
	if fd.Kind() != protoreflect.EnumKind {
		return nil
	}

	var disallowed map[int32]struct{}
	var allowed map[int32]struct{}
	if rules != nil && rules.GetEnum() != nil {
		if notIn := rules.GetEnum().GetNotIn(); len(notIn) > 0 {
			disallowed = make(map[int32]struct{}, len(notIn))
			for _, n := range notIn {
				disallowed[n] = struct{}{}
			}
		}
		if in := rules.GetEnum().GetIn(); len(in) > 0 {
			allowed = make(map[int32]struct{}, len(in))
			for _, n := range in {
				allowed[n] = struct{}{}
			}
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
		if allowed != nil {
			if _, ok := allowed[num]; !ok {
				continue
			}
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
		r, size := utf8.DecodeRuneInString(part)
		if r == utf8.RuneError && size <= 1 {
			continue
		}
		parts[i] = string(unicode.ToUpper(r)) + strings.ToLower(part[size:])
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
