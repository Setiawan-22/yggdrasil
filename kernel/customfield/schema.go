package customfield

import (
	"context"

	uiv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/ui/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
)

const customFieldsOrderBase int32 = 1000

// ToFieldSchemas converts tenant custom field definitions into uiv1.FieldSchema
// metadata so DynamicForm renders custom fields without frontend code changes.
func ToFieldSchemas(defs []db.CoreCustomFieldDefinition) []*uiv1.FieldSchema {
	out := make([]*uiv1.FieldSchema, 0, len(defs))
	for idx, d := range defs {
		if !d.IsActive {
			continue
		}
		opts, _ := parseFieldOptions(d.OptionsJson)
		protoType, defaultWidget := mapFieldTypeToUI(d.FieldType)

		widget := opts.Widget
		if widget == "" {
			widget = defaultWidget
		}
		group := opts.Group
		if group == "" {
			group = "custom_fields"
		}
		width := opts.Width
		if width <= 0 {
			width = 180
		}
		filterable := true
		if opts.Filterable != nil {
			filterable = *opts.Filterable
		}
		sortable := false
		if opts.Sortable != nil {
			sortable = *opts.Sortable
		}

		enumOpts := make([]*uiv1.EnumOption, 0, len(opts.Options))
		for optIdx, opt := range opts.Options {
			enumOpts = append(enumOpts, &uiv1.EnumOption{
				Value:   opt.Value,
				Label:   opt.Label,
				I18NKey: opt.I18nKey,
				Number:  int32(optIdx + 1),
			})
		}

		out = append(out, &uiv1.FieldSchema{
			Name:        d.FieldKey,
			JsonName:    "custom_fields." + d.FieldKey,
			Number:      customFieldsOrderBase + int32(idx+1),
			ProtoType:   protoType,
			Label:       d.Label,
			I18NKey:     d.I18nKey.String,
			Widget:      widget,
			Order:       customFieldsOrderBase + d.DisplayOrder,
			Group:       group,
			Placeholder: opts.Placeholder,
			Required:    d.IsRequired,
			Optional:    !d.IsRequired,
			EnumOptions: enumOpts,
			Width:       width,
			Sortable:    sortable,
			Filterable:  filterable,
		})
	}
	return out
}

// ToGridColumns converts tenant custom field definitions into uiv1.GridColumnSchema
// columns for DynamicGrid display.
func ToGridColumns(defs []db.CoreCustomFieldDefinition) []*uiv1.GridColumnSchema {
	fields := ToFieldSchemas(defs)
	cols := make([]*uiv1.GridColumnSchema, 0, len(fields))
	for _, f := range fields {
		cols = append(cols, &uiv1.GridColumnSchema{
			Name:       f.GetName(),
			JsonName:   f.GetJsonName(),
			ProtoType:  f.GetProtoType(),
			Label:      f.GetLabel(),
			I18NKey:    f.GetI18NKey(),
			Widget:     f.GetWidget(),
			Order:      f.GetOrder(),
			Width:      f.GetWidth(),
			Sortable:   f.GetSortable(),
			Filterable: f.GetFilterable(),
			Hidden:     f.GetHidden(),
		})
	}
	return cols
}

// GetEntityFieldSchemas loads active definitions for entityType and converts them to FieldSchema[].
func (s *Service) GetEntityFieldSchemas(ctx context.Context, tc txmanager.TxContext, entityType string) ([]*uiv1.FieldSchema, error) {
	defs, err := s.ListActiveDefinitions(ctx, tc, entityType)
	if err != nil {
		return nil, err
	}
	return ToFieldSchemas(defs), nil
}

// InjectIntoFormSchema returns a shallow-cloned FormSchema with active tenant
// custom fields for entityType appended cleanly without mutating base.
func (s *Service) InjectIntoFormSchema(ctx context.Context, tc txmanager.TxContext, entityType string, base *uiv1.FormSchema) (*uiv1.FormSchema, error) {
	customFields, err := s.GetEntityFieldSchemas(ctx, tc, entityType)
	if err != nil {
		return nil, err
	}
	name := entityType
	var baseFields []*uiv1.FieldSchema
	if base != nil {
		if base.GetName() != "" {
			name = base.GetName()
		}
		baseFields = base.GetFields()
	}
	merged := make([]*uiv1.FieldSchema, 0, len(baseFields)+len(customFields))
	merged = append(merged, baseFields...)
	merged = append(merged, customFields...)
	return &uiv1.FormSchema{
		Name:   name,
		Fields: merged,
	}, nil
}

// InjectIntoGridSchema returns a shallow-cloned GridSchema with active tenant
// custom columns for entityType appended cleanly without mutating base.
func (s *Service) InjectIntoGridSchema(ctx context.Context, tc txmanager.TxContext, entityType string, base *uiv1.GridSchema) (*uiv1.GridSchema, error) {
	defs, err := s.ListActiveDefinitions(ctx, tc, entityType)
	if err != nil {
		return nil, err
	}
	customCols := ToGridColumns(defs)
	name := entityType
	var baseCols []*uiv1.GridColumnSchema
	if base != nil {
		if base.GetName() != "" {
			name = base.GetName()
		}
		baseCols = base.GetColumns()
	}
	merged := make([]*uiv1.GridColumnSchema, 0, len(baseCols)+len(customCols))
	merged = append(merged, baseCols...)
	merged = append(merged, customCols...)
	return &uiv1.GridSchema{
		Name:    name,
		Columns: merged,
	}, nil
}

func mapFieldTypeToUI(fieldType string) (protoType, widget string) {
	switch fieldType {
	case TypeNumber:
		return "int64", "number"
	case TypeDecimal:
		return "string", "decimal"
	case TypeBool:
		return "bool", "checkbox"
	case TypeDate:
		return "string", "date"
	case TypeSelect:
		return "string", "select"
	case TypeJSON:
		return "string", "json-editor"
	default:
		return "string", "text"
	}
}
