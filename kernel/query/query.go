package query

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	queryv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/query/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// ColumnType defines the strict coercion target for a queryable column.
type ColumnType uint8

const (
	TypeText ColumnType = iota
	TypeUUID
	TypeInt64
	TypeBool
	TypeTimestamptz
	TypeDecimal
)

// ColumnDef configures a single allowlisted logical field on an entity.
type ColumnDef struct {
	SQLColumn  string
	Type       ColumnType
	Filterable bool
	Sortable   bool
	Searchable bool
}

// SortDefault defines a fallback sort column when a request omits sorts.
type SortDefault struct {
	Field string
	Desc  bool
}

// EntitySpec defines the allowlist, defaults, and pagination bounds for an entity query.
type EntitySpec struct {
	Columns         map[string]ColumnDef
	DefaultSort     []SortDefault
	IDColumn        string
	MaxPageSize     int
	DefaultPageSize int
}

// SortClauseResolved represents a validated sort column resolved to its SQL expression.
type SortClauseResolved struct {
	Field     string
	SQLColumn string
	Type      ColumnType
	Desc      bool
}

// CompiledQuery holds the parameterized SQL fragments and resolved sort/limit metadata.
type CompiledQuery struct {
	WhereSQL   string
	OrderBySQL string
	Limit      int32
	Args       []any
	SortSpec   []SortClauseResolved
}

const (
	defaultPageSizeLimit = 25
	defaultMaxPageSize   = 200
	maxFilterClauses     = 25
	maxSortClauses       = 5
	maxInItems           = 100
	maxSearchLen         = 128
)

var sqlIdentPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*(\.[a-zA-Z_][a-zA-Z0-9_]*)?$`)

// Build validates req against spec and compiles parameterized PostgreSQL WHERE/ORDER BY/LIMIT clauses.
func Build(req *queryv1.QueryRequest, spec EntitySpec) (*CompiledQuery, error) {
	return buildWithSecret(req, spec, defaultCursorHMACKey)
}

func buildWithSecret(req *queryv1.QueryRequest, spec EntitySpec, secret []byte) (*CompiledQuery, error) {
	if req == nil {
		req = &queryv1.QueryRequest{}
	}

	if err := validateEntitySpec(spec); err != nil {
		return nil, err
	}

	limit, err := resolveLimit(req.GetPageSize(), spec)
	if err != nil {
		return nil, err
	}

	sortSpec, err := resolveSortSpec(req.GetSorts(), spec)
	if err != nil {
		return nil, err
	}

	var (
		clauses []string
		args    []any
	)

	nextParam := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}

	filters := req.GetFilters()
	if len(filters) > maxFilterClauses {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "filters",
			Code:    "MAX_ITEMS",
			I18NKey: "err.validation.max_items",
			Params:  map[string]string{"max": strconv.Itoa(maxFilterClauses)},
		})
	}

	for i, f := range filters {
		sqlFrag, err := compileFilterClause(i, f, spec, nextParam)
		if err != nil {
			return nil, err
		}
		clauses = append(clauses, sqlFrag)
	}

	if search := strings.TrimSpace(req.GetSearch()); search != "" {
		if len(search) > maxSearchLen {
			return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "search",
				Code:    "MAX_LEN",
				I18NKey: "err.validation.max_len",
				Params:  map[string]string{"max": strconv.Itoa(maxSearchLen)},
			})
		}
		searchFrag, err := compileSearchClause(search, spec, nextParam)
		if err != nil {
			return nil, err
		}
		clauses = append(clauses, searchFrag)
	}

	if rawCursor := req.GetCursor(); rawCursor != "" {
		cursor, err := decodeCursorWithSecret(secret, rawCursor, sortSpec)
		if err != nil {
			return nil, err
		}
		cursorFrag := compileCursorPredicate(sortSpec, cursor.Keys, nextParam)
		if cursorFrag != "" {
			clauses = append(clauses, cursorFrag)
		}
	}

	whereSQL := "TRUE"
	if len(clauses) > 0 {
		whereSQL = strings.Join(clauses, " AND ")
	}

	orderParts := make([]string, len(sortSpec))
	for i, s := range sortSpec {
		dir := "ASC"
		if s.Desc {
			dir = "DESC"
		}
		orderParts[i] = s.SQLColumn + " " + dir
	}

	return &CompiledQuery{
		WhereSQL:   whereSQL,
		OrderBySQL: strings.Join(orderParts, ", "),
		Limit:      limit,
		Args:       args,
		SortSpec:   sortSpec,
	}, nil
}

// BuildPageInfo constructs ygg.query.v1.PageInfo from the fetched row count and requested page limit.
// Callers should query with LIMIT (cq.Limit + 1) so totalReturned > limit indicates another page exists.
func BuildPageInfo(totalReturned int, limit int32, nextCursorFn func() string) *queryv1.PageInfo {
	hasNext := limit > 0 && totalReturned > int(limit)
	var nextCursor string
	if hasNext && nextCursorFn != nil {
		nextCursor = nextCursorFn()
	}
	return &queryv1.PageInfo{
		NextCursor:  nextCursor,
		HasNextPage: hasNext,
	}
}

func validateEntitySpec(spec EntitySpec) error {
	for field, def := range spec.Columns {
		if field == "" {
			return errcontract.Internal(fmt.Errorf("query: empty column field name in spec"))
		}
		if !sqlIdentPattern.MatchString(def.SQLColumn) {
			return errcontract.Internal(fmt.Errorf("query: invalid sql column %q for field %q", def.SQLColumn, field))
		}
		if !isValidColumnType(def.Type) {
			return errcontract.Internal(fmt.Errorf("query: unsupported column type %d for field %q", def.Type, field))
		}
	}
	return nil
}

func resolveLimit(pageSize int32, spec EntitySpec) (int32, error) {
	if pageSize < 0 {
		return 0, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "page_size",
			Code:    "INVALID_VALUE",
			I18NKey: "err.validation.min_value",
		})
	}
	maxSize := spec.MaxPageSize
	if maxSize <= 0 || maxSize > defaultMaxPageSize {
		maxSize = defaultMaxPageSize
	}
	defSize := spec.DefaultPageSize
	if defSize <= 0 {
		defSize = defaultPageSizeLimit
	}
	if defSize > maxSize {
		defSize = maxSize
	}
	if pageSize == 0 {
		return int32(defSize), nil
	}
	if int(pageSize) > maxSize {
		return int32(maxSize), nil
	}
	return pageSize, nil
}

func resolveSortSpec(reqSorts []*queryv1.SortClause, spec EntitySpec) ([]SortClauseResolved, error) {
	if len(reqSorts) > maxSortClauses {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "sorts",
			Code:    "MAX_ITEMS",
			I18NKey: "err.validation.max_items",
			Params:  map[string]string{"max": strconv.Itoa(maxSortClauses)},
		})
	}

	resolved := make([]SortClauseResolved, 0, len(reqSorts)+1)
	seen := make(map[string]struct{}, len(reqSorts)+1)

	if len(reqSorts) > 0 {
		for i, sc := range reqSorts {
			if sc == nil {
				return nil, validationFieldError(fmt.Sprintf("sorts[%d]", i), "REQUIRED", "err.validation.required")
			}
			field := sc.GetField()
			col, ok := spec.Columns[field]
			if !ok || !col.Sortable {
				return nil, validationFieldError(fmt.Sprintf("sorts[%d].field", i), "INVALID_SORT_FIELD", "err.query.invalid_sort_field")
			}
			if _, dup := seen[field]; dup {
				return nil, validationFieldError(fmt.Sprintf("sorts[%d].field", i), "DUPLICATE_SORT_FIELD", "err.query.duplicate_sort_field")
			}
			var desc bool
			switch sc.GetDirection() {
			case queryv1.SortDirection_SORT_DIRECTION_ASC:
				desc = false
			case queryv1.SortDirection_SORT_DIRECTION_DESC:
				desc = true
			default:
				return nil, validationFieldError(fmt.Sprintf("sorts[%d].direction", i), "INVALID_SORT_DIRECTION", "err.query.invalid_sort_direction")
			}
			seen[field] = struct{}{}
			resolved = append(resolved, SortClauseResolved{
				Field:     field,
				SQLColumn: col.SQLColumn,
				Type:      col.Type,
				Desc:      desc,
			})
		}
	} else {
		for _, ds := range spec.DefaultSort {
			col, ok := spec.Columns[ds.Field]
			if !ok || !col.Sortable {
				return nil, errcontract.Internal(fmt.Errorf("query: invalid default sort field %q", ds.Field))
			}
			if _, dup := seen[ds.Field]; dup {
				continue
			}
			seen[ds.Field] = struct{}{}
			resolved = append(resolved, SortClauseResolved{
				Field:     ds.Field,
				SQLColumn: col.SQLColumn,
				Type:      col.Type,
				Desc:      ds.Desc,
			})
		}
	}

	idClause, err := resolveIDTieBreaker(spec, resolved)
	if err != nil {
		return nil, err
	}
	hasID := false
	for _, s := range resolved {
		if s.SQLColumn == idClause.SQLColumn || s.Field == idClause.Field {
			hasID = true
			break
		}
	}
	if !hasID {
		resolved = append(resolved, idClause)
	}
	return resolved, nil
}

func resolveIDTieBreaker(spec EntitySpec, existing []SortClauseResolved) (SortClauseResolved, error) {
	tieDesc := false
	if len(existing) > 0 {
		tieDesc = existing[len(existing)-1].Desc
	}

	idCol := strings.TrimSpace(spec.IDColumn)
	if idCol == "" {
		if col, ok := spec.Columns["id"]; ok {
			return SortClauseResolved{
				Field:     "id",
				SQLColumn: col.SQLColumn,
				Type:      col.Type,
				Desc:      tieDesc,
			}, nil
		}
		return SortClauseResolved{
			Field:     "id",
			SQLColumn: "id",
			Type:      TypeUUID,
			Desc:      tieDesc,
		}, nil
	}

	if col, ok := spec.Columns[idCol]; ok {
		return SortClauseResolved{
			Field:     idCol,
			SQLColumn: col.SQLColumn,
			Type:      col.Type,
			Desc:      tieDesc,
		}, nil
	}

	for field, col := range spec.Columns {
		if col.SQLColumn == idCol {
			return SortClauseResolved{
				Field:     field,
				SQLColumn: col.SQLColumn,
				Type:      col.Type,
				Desc:      tieDesc,
			}, nil
		}
	}

	if !sqlIdentPattern.MatchString(idCol) {
		return SortClauseResolved{}, errcontract.Internal(fmt.Errorf("query: invalid IDColumn %q", spec.IDColumn))
	}
	return SortClauseResolved{
		Field:     idCol,
		SQLColumn: idCol,
		Type:      TypeUUID,
		Desc:      tieDesc,
	}, nil
}

func compileFilterClause(idx int, f *queryv1.FilterClause, spec EntitySpec, nextParam func(any) string) (string, error) {
	if f == nil {
		return "", validationFieldError(fmt.Sprintf("filters[%d]", idx), "REQUIRED", "err.validation.required")
	}
	field := f.GetField()
	col, ok := spec.Columns[field]
	if !ok || !col.Filterable {
		return "", validationFieldError(fmt.Sprintf("filters[%d].field", idx), "INVALID_FILTER_FIELD", "err.query.invalid_filter_field")
	}

	op := f.GetOperator()
	switch op {
	case queryv1.FilterOperator_FILTER_OPERATOR_IS_NULL:
		return col.SQLColumn + " IS NULL", nil
	case queryv1.FilterOperator_FILTER_OPERATOR_IS_NOT_NULL:
		return col.SQLColumn + " IS NOT NULL", nil

	case queryv1.FilterOperator_FILTER_OPERATOR_EQ,
		queryv1.FilterOperator_FILTER_OPERATOR_NEQ,
		queryv1.FilterOperator_FILTER_OPERATOR_GT,
		queryv1.FilterOperator_FILTER_OPERATOR_GTE,
		queryv1.FilterOperator_FILTER_OPERATOR_LT,
		queryv1.FilterOperator_FILTER_OPERATOR_LTE:
		if col.Type == TypeBool && op != queryv1.FilterOperator_FILTER_OPERATOR_EQ && op != queryv1.FilterOperator_FILTER_OPERATOR_NEQ {
			return "", validationFieldError(fmt.Sprintf("filters[%d].operator", idx), "UNSUPPORTED_OPERATOR", "err.query.unsupported_operator")
		}
		val, err := coerceValue(col.Type, f.GetValue())
		if err != nil {
			return "", validationFieldError(fmt.Sprintf("filters[%d].value", idx), "INVALID_FILTER_VALUE", "err.query.invalid_filter_value")
		}
		return fmt.Sprintf("%s %s %s", col.SQLColumn, sqlCompareOp(op), nextParam(val)), nil

	case queryv1.FilterOperator_FILTER_OPERATOR_IN:
		vals := f.GetValues()
		if len(vals) == 0 {
			return "", validationFieldError(fmt.Sprintf("filters[%d].values", idx), "MIN_ITEMS", "err.validation.min_items")
		}
		if len(vals) > maxInItems {
			return "", validationFieldError(fmt.Sprintf("filters[%d].values", idx), "MAX_ITEMS", "err.validation.max_items")
		}
		placeholders := make([]string, len(vals))
		for j, raw := range vals {
			coerced, err := coerceValue(col.Type, raw)
			if err != nil {
				return "", validationFieldError(fmt.Sprintf("filters[%d].values[%d]", idx, j), "INVALID_FILTER_VALUE", "err.query.invalid_filter_value")
			}
			placeholders[j] = nextParam(coerced)
		}
		return fmt.Sprintf("%s IN (%s)", col.SQLColumn, strings.Join(placeholders, ", ")), nil

	case queryv1.FilterOperator_FILTER_OPERATOR_CONTAINS,
		queryv1.FilterOperator_FILTER_OPERATOR_STARTS_WITH:
		if col.Type != TypeText {
			return "", validationFieldError(fmt.Sprintf("filters[%d].operator", idx), "UNSUPPORTED_OPERATOR", "err.query.unsupported_operator")
		}
		raw := f.GetValue()
		if raw == "" {
			return "", validationFieldError(fmt.Sprintf("filters[%d].value", idx), "REQUIRED", "err.validation.required")
		}
		escaped := escapeILIKE(raw)
		pattern := escaped + "%"
		if op == queryv1.FilterOperator_FILTER_OPERATOR_CONTAINS {
			pattern = "%" + pattern
		}
		return fmt.Sprintf(`%s ILIKE %s ESCAPE '\'`, col.SQLColumn, nextParam(pattern)), nil

	default:
		return "", validationFieldError(fmt.Sprintf("filters[%d].operator", idx), "INVALID_OPERATOR", "err.query.invalid_operator")
	}
}

func compileSearchClause(search string, spec EntitySpec, nextParam func(any) string) (string, error) {
	var searchableFields []string
	for field, col := range spec.Columns {
		if col.Searchable {
			searchableFields = append(searchableFields, field)
		}
	}
	if len(searchableFields) == 0 {
		return "", validationFieldError("search", "SEARCH_NOT_SUPPORTED", "err.query.search_not_supported")
	}
	sort.Strings(searchableFields)

	patternParam := nextParam("%" + escapeILIKE(search) + "%")
	parts := make([]string, 0, len(searchableFields))
	for _, field := range searchableFields {
		col := spec.Columns[field]
		expr := col.SQLColumn
		if col.Type != TypeText {
			expr = fmt.Sprintf("CAST(%s AS TEXT)", col.SQLColumn)
		}
		parts = append(parts, fmt.Sprintf(`%s ILIKE %s ESCAPE '\'`, expr, patternParam))
	}
	return "(" + strings.Join(parts, " OR ") + ")", nil
}

func compileCursorPredicate(sortSpec []SortClauseResolved, keys []CursorKey, nextParam func(any) string) string {
	if len(sortSpec) == 0 || len(keys) != len(sortSpec) {
		return ""
	}

	paramRefs := make([]string, len(keys))
	for i, k := range keys {
		if !k.Null {
			paramRefs[i] = nextParam(k.Value)
		}
	}

	var branches []string
	for i, s := range sortSpec {
		var cmpCond string
		k := keys[i]
		if k.Null {
			if s.Desc {
				// DESC defaults to NULLS FIRST in PostgreSQL, so non-NULL rows follow NULL.
				cmpCond = s.SQLColumn + " IS NOT NULL"
			}
		} else {
			if s.Desc {
				cmpCond = fmt.Sprintf("%s < %s", s.SQLColumn, paramRefs[i])
			} else {
				// ASC defaults to NULLS LAST in PostgreSQL, so NULL rows follow non-NULL values.
				cmpCond = fmt.Sprintf("(%s > %s OR %s IS NULL)", s.SQLColumn, paramRefs[i], s.SQLColumn)
			}
		}
		if cmpCond == "" {
			continue
		}

		if i == 0 {
			branches = append(branches, "("+cmpCond+")")
			continue
		}

		eqParts := make([]string, 0, i+1)
		for j := 0; j < i; j++ {
			if keys[j].Null {
				eqParts = append(eqParts, sortSpec[j].SQLColumn+" IS NULL")
			} else {
				eqParts = append(eqParts, fmt.Sprintf("%s = %s", sortSpec[j].SQLColumn, paramRefs[j]))
			}
		}
		eqParts = append(eqParts, cmpCond)
		branches = append(branches, "("+strings.Join(eqParts, " AND ")+")")
	}

	if len(branches) == 0 {
		return "FALSE"
	}
	if len(branches) == 1 {
		return branches[0]
	}
	return "(" + strings.Join(branches, " OR ") + ")"
}

func sqlCompareOp(op queryv1.FilterOperator) string {
	switch op {
	case queryv1.FilterOperator_FILTER_OPERATOR_EQ:
		return "="
	case queryv1.FilterOperator_FILTER_OPERATOR_NEQ:
		return "<>"
	case queryv1.FilterOperator_FILTER_OPERATOR_GT:
		return ">"
	case queryv1.FilterOperator_FILTER_OPERATOR_GTE:
		return ">="
	case queryv1.FilterOperator_FILTER_OPERATOR_LT:
		return "<"
	case queryv1.FilterOperator_FILTER_OPERATOR_LTE:
		return "<="
	default:
		return "="
	}
}

func escapeILIKE(s string) string {
	replacer := strings.NewReplacer(
		`\`, `\\`,
		`%`, `\%`,
		`_`, `\_`,
	)
	return replacer.Replace(s)
}

func coerceValue(colType ColumnType, raw string) (any, error) {
	switch colType {
	case TypeText:
		return raw, nil
	case TypeUUID:
		id, err := uuid.Parse(strings.TrimSpace(raw))
		if err != nil {
			return nil, err
		}
		return id, nil
	case TypeInt64:
		v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil {
			return nil, err
		}
		return v, nil
	case TypeBool:
		b, err := strconv.ParseBool(strings.TrimSpace(raw))
		if err != nil {
			return nil, err
		}
		return b, nil
	case TypeTimestamptz:
		t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw))
		if err != nil {
			return nil, err
		}
		return t.UTC(), nil
	case TypeDecimal:
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return nil, fmt.Errorf("empty decimal")
		}
		d, err := decimal.NewFromString(trimmed)
		if err != nil {
			return nil, err
		}
		return d, nil
	default:
		return nil, fmt.Errorf("unsupported column type %d", colType)
	}
}

func isValidColumnType(t ColumnType) bool {
	return t <= TypeDecimal
}

func validationFieldError(field, code, i18nKey string) error {
	return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
		Field:   field,
		Code:    code,
		I18NKey: i18nKey,
		Params: map[string]string{
			"field": field,
		},
	})
}
