package query_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	queryv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/query/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/query"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/shopspring/decimal"
)

const defaultTestAppDSN = "postgres://ygg_app:ygg_app_dev_password@127.0.0.1:5432/yggdrasil?sslmode=disable"

func testAppDSN() string {
	if dsn := os.Getenv("YGG_TEST_APP_DSN"); dsn != "" {
		return dsn
	}
	return defaultTestAppDSN
}

func mustPoolAndTM(t *testing.T) (*pgxpool.Pool, *txmanager.TxManager) {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testAppDSN())
	if err != nil {
		t.Fatalf("parse pool config: %v", err)
	}
	cfg.MaxConns = 4
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect pgxpool: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("ping postgres: %v", err)
	}
	t.Cleanup(pool.Close)

	tm, err := txmanager.New(pool, obs.NewLogger(nil, 0))
	if err != nil {
		t.Fatalf("txmanager.New: %v", err)
	}
	return pool, tm
}

func mustUUIDv7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid.NewV7: %v", err)
	}
	return id
}

func testSpec() query.EntitySpec {
	return query.EntitySpec{
		Columns: map[string]query.ColumnDef{
			"id":         {SQLColumn: "id", Type: query.TypeUUID, Filterable: true, Sortable: true},
			"title":      {SQLColumn: "title", Type: query.TypeText, Filterable: true, Sortable: true, Searchable: true},
			"code":       {SQLColumn: "code", Type: query.TypeText, Filterable: true, Sortable: true, Searchable: true},
			"priority":   {SQLColumn: "priority", Type: query.TypeInt64, Filterable: true, Sortable: true},
			"active":     {SQLColumn: "active", Type: query.TypeBool, Filterable: true, Sortable: true},
			"amount":     {SQLColumn: "amount", Type: query.TypeDecimal, Filterable: true, Sortable: true},
			"created_at": {SQLColumn: "created_at", Type: query.TypeTimestamptz, Filterable: true, Sortable: true},
			"internal":   {SQLColumn: "internal_secret", Type: query.TypeText, Filterable: false, Sortable: false},
		},
		DefaultSort: []query.SortDefault{
			{Field: "created_at", Desc: true},
		},
		IDColumn:        "id",
		MaxPageSize:     50,
		DefaultPageSize: 10,
	}
}

func assertValidationFailed(t *testing.T, err error, wantField string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected ValidationFailed error on field %q, got nil", wantField)
	}
	var ce *errcontract.Error
	if !errors.As(err, &ce) {
		t.Fatalf("expected *errcontract.Error, got %T: %v", err, err)
	}
	if ce.Code != "VALIDATION_FAILED" || ce.ConnectCode != connect.CodeInvalidArgument {
		t.Fatalf("unexpected contract error: code=%s connect=%v", ce.Code, ce.ConnectCode)
	}
	if wantField != "" {
		found := false
		for _, fe := range ce.FieldErrors {
			if fe.GetField() == wantField {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected field error on %q, got %+v", wantField, ce.FieldErrors)
		}
	}
}

func TestBuild_AllowlistSQLiAndValidation(t *testing.T) {
	spec := testSpec()

	sqliFields := []string{
		"",
		"unknown",
		"internal",
		"title = 'x' OR 1=1 --",
		"1; DROP TABLE core.users; --",
		"password_hash",
	}
	for _, field := range sqliFields {
		_, err := query.Build(&queryv1.QueryRequest{
			Filters: []*queryv1.FilterClause{{
				Field:    field,
				Operator: queryv1.FilterOperator_FILTER_OPERATOR_EQ,
				Value:    "foo",
			}},
		}, spec)
		assertValidationFailed(t, err, "filters[0].field")

		_, err = query.Build(&queryv1.QueryRequest{
			Sorts: []*queryv1.SortClause{{
				Field:     field,
				Direction: queryv1.SortDirection_SORT_DIRECTION_ASC,
			}},
		}, spec)
		assertValidationFailed(t, err, "sorts[0].field")
	}

	// Unspecified operator / direction
	_, err := query.Build(&queryv1.QueryRequest{
		Filters: []*queryv1.FilterClause{{Field: "title", Operator: queryv1.FilterOperator_FILTER_OPERATOR_UNSPECIFIED, Value: "a"}},
	}, spec)
	assertValidationFailed(t, err, "filters[0].operator")

	_, err = query.Build(&queryv1.QueryRequest{
		Sorts: []*queryv1.SortClause{{Field: "title", Direction: queryv1.SortDirection_SORT_DIRECTION_UNSPECIFIED}},
	}, spec)
	assertValidationFailed(t, err, "sorts[0].direction")

	// Duplicate sort field
	_, err = query.Build(&queryv1.QueryRequest{
		Sorts: []*queryv1.SortClause{
			{Field: "title", Direction: queryv1.SortDirection_SORT_DIRECTION_ASC},
			{Field: "title", Direction: queryv1.SortDirection_SORT_DIRECTION_DESC},
		},
	}, spec)
	assertValidationFailed(t, err, "sorts[1].field")

	// Strict type coercion errors
	badTypes := []struct {
		field string
		op    queryv1.FilterOperator
		value string
		want  string
	}{
		{"id", queryv1.FilterOperator_FILTER_OPERATOR_EQ, "not-a-uuid", "filters[0].value"},
		{"priority", queryv1.FilterOperator_FILTER_OPERATOR_GT, "12.5", "filters[0].value"},
		{"active", queryv1.FilterOperator_FILTER_OPERATOR_EQ, "maybe", "filters[0].value"},
		{"active", queryv1.FilterOperator_FILTER_OPERATOR_GT, "true", "filters[0].operator"},
		{"created_at", queryv1.FilterOperator_FILTER_OPERATOR_GTE, "2026-99-99", "filters[0].value"},
		{"amount", queryv1.FilterOperator_FILTER_OPERATOR_LTE, "NaN", "filters[0].value"},
		{"amount", queryv1.FilterOperator_FILTER_OPERATOR_CONTAINS, "10", "filters[0].operator"},
		{"title", queryv1.FilterOperator_FILTER_OPERATOR_CONTAINS, "", "filters[0].value"},
	}
	for _, tc := range badTypes {
		_, err := query.Build(&queryv1.QueryRequest{
			Filters: []*queryv1.FilterClause{{Field: tc.field, Operator: tc.op, Value: tc.value}},
		}, spec)
		assertValidationFailed(t, err, tc.want)
	}

	// IN empty & over-limit
	_, err = query.Build(&queryv1.QueryRequest{
		Filters: []*queryv1.FilterClause{{Field: "priority", Operator: queryv1.FilterOperator_FILTER_OPERATOR_IN}},
	}, spec)
	assertValidationFailed(t, err, "filters[0].values")

	tooMany := make([]string, 101)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("%d", i)
	}
	_, err = query.Build(&queryv1.QueryRequest{
		Filters: []*queryv1.FilterClause{{Field: "priority", Operator: queryv1.FilterOperator_FILTER_OPERATOR_IN, Values: tooMany}},
	}, spec)
	assertValidationFailed(t, err, "filters[0].values")

	// Negative page size & clamping to MaxPageSize
	_, err = query.Build(&queryv1.QueryRequest{PageSize: -1}, spec)
	assertValidationFailed(t, err, "page_size")

	clamped, err := query.Build(&queryv1.QueryRequest{PageSize: 999}, spec)
	if err != nil {
		t.Fatalf("Build clamped page size: %v", err)
	}
	if clamped.Limit != 50 {
		t.Fatalf("clamped limit = %d, want 50", clamped.Limit)
	}

	defQuery, err := query.Build(nil, spec)
	if err != nil {
		t.Fatalf("Build(nil, spec): %v", err)
	}
	if defQuery.Limit != 10 || defQuery.WhereSQL != "TRUE" || defQuery.OrderBySQL != "created_at DESC, id DESC" {
		t.Fatalf("unexpected default query: %+v", defQuery)
	}
}

func TestBuild_CursorHMACAndTamperRejection(t *testing.T) {
	spec := testSpec()
	cq, err := query.Build(&queryv1.QueryRequest{
		Sorts: []*queryv1.SortClause{
			{Field: "priority", Direction: queryv1.SortDirection_SORT_DIRECTION_ASC},
		},
	}, spec)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	rowID := mustUUIDv7(t)
	cur, err := query.EncodeCursor(cq.SortSpec, int64(5), rowID)
	if err != nil {
		t.Fatalf("EncodeCursor: %v", err)
	}

	decoded, err := query.DecodeCursor(cur, cq.SortSpec)
	if err != nil {
		t.Fatalf("DecodeCursor: %v", err)
	}
	if len(decoded.Keys) != 2 || decoded.Keys[0].Value != int64(5) || decoded.Keys[1].Value != rowID {
		t.Fatalf("unexpected decoded cursor: %+v", decoded.Keys)
	}

	// Tamper JSON payload inside cursor without updating HMAC
	rawJSON, err := base64.RawURLEncoding.DecodeString(cur)
	if err != nil {
		t.Fatalf("decode base64: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(rawJSON, &payload); err != nil {
		t.Fatalf("unmarshal cursor json: %v", err)
	}
	keys := payload["k"].([]any)
	keys[0].(map[string]any)["s"] = "999"
	tamperedBytes, _ := json.Marshal(payload)
	tamperedCursor := base64.RawURLEncoding.EncodeToString(tamperedBytes)

	_, err = query.Build(&queryv1.QueryRequest{
		Sorts:  []*queryv1.SortClause{{Field: "priority", Direction: queryv1.SortDirection_SORT_DIRECTION_ASC}},
		Cursor: tamperedCursor,
	}, spec)
	assertValidationFailed(t, err, "cursor")

	// Reject cursor encoded with a different sort order
	_, err = query.Build(&queryv1.QueryRequest{
		Sorts:  []*queryv1.SortClause{{Field: "priority", Direction: queryv1.SortDirection_SORT_DIRECTION_DESC}},
		Cursor: cur,
	}, spec)
	assertValidationFailed(t, err, "cursor")

	// Reject wrong secret
	_, err = query.DecodeCursorWithSecret([]byte("wrong-secret-0123456789abcdef0123"), cur, cq.SortSpec)
	assertValidationFailed(t, err, "cursor")

	// BuildPageInfo checks
	noNext := query.BuildPageInfo(10, 10, func() string { return "should-not-run" })
	if noNext.GetHasNextPage() || noNext.GetNextCursor() != "" {
		t.Fatalf("expected no next page, got %+v", noNext)
	}
	hasNext := query.BuildPageInfo(11, 10, func() string { return cur })
	if !hasNext.GetHasNextPage() || hasNext.GetNextCursor() != cur {
		t.Fatalf("expected next page with cursor, got %+v", hasNext)
	}
}

func TestPostgres17_AllOperatorsMultiSortAndCursorPagination(t *testing.T) {
	_, tm := mustPoolAndTM(t)
	ctx := context.Background()

	// Test all 6 ColumnTypes + all 11 FilterOperators + escaped ILIKE + multi-sort + keyset pagination in real PG17.
	baseTime := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	type row struct {
		ID        uuid.UUID
		Title     string
		Note      pgtype.Text
		Priority  int64
		Active    bool
		Amount    decimal.Decimal
		CreatedAt time.Time
	}
	rows := []row{
		{ID: uuid.MustParse("01930000-0000-7000-8000-000000000001"), Title: "alpha_100% real", Note: pgtype.Text{String: "first", Valid: true}, Priority: 2, Active: true, Amount: decimal.RequireFromString("100.50"), CreatedAt: baseTime},
		{ID: uuid.MustParse("01930000-0000-7000-8000-000000000002"), Title: `beta\slash`, Note: pgtype.Text{Valid: false}, Priority: 2, Active: true, Amount: decimal.RequireFromString("250.75"), CreatedAt: baseTime.Add(time.Minute)},
		{ID: uuid.MustParse("01930000-0000-7000-8000-000000000003"), Title: "alpha_normal", Note: pgtype.Text{String: "third", Valid: true}, Priority: 1, Active: false, Amount: decimal.RequireFromString("50.00"), CreatedAt: baseTime.Add(2 * time.Minute)},
		{ID: uuid.MustParse("01930000-0000-7000-8000-000000000004"), Title: "gamma_item", Note: pgtype.Text{Valid: false}, Priority: 3, Active: true, Amount: decimal.RequireFromString("250.75"), CreatedAt: baseTime.Add(3 * time.Minute)},
		{ID: uuid.MustParse("01930000-0000-7000-8000-000000000005"), Title: "delta_item", Note: pgtype.Text{String: "fifth", Valid: true}, Priority: 2, Active: false, Amount: decimal.RequireFromString("10.25"), CreatedAt: baseTime.Add(4 * time.Minute)},
	}

	cteSQL := `
		WITH dataset (id, title, note, priority, active, amount, created_at) AS (
			VALUES
				('01930000-0000-7000-8000-000000000001'::uuid, 'alpha_100% real'::text, 'first'::text, 2::bigint, true::boolean, 100.5000::numeric(18,4), '2026-11-01T10:00:00Z'::timestamptz),
				('01930000-0000-7000-8000-000000000002'::uuid, 'beta\slash'::text, NULL::text, 2::bigint, true::boolean, 250.7500::numeric(18,4), '2026-11-01T10:01:00Z'::timestamptz),
				('01930000-0000-7000-8000-000000000003'::uuid, 'alpha_normal'::text, 'third'::text, 1::bigint, false::boolean, 50.0000::numeric(18,4), '2026-11-01T10:02:00Z'::timestamptz),
				('01930000-0000-7000-8000-000000000004'::uuid, 'gamma_item'::text, NULL::text, 3::bigint, true::boolean, 250.7500::numeric(18,4), '2026-11-01T10:03:00Z'::timestamptz),
				('01930000-0000-7000-8000-000000000005'::uuid, 'delta_item'::text, 'fifth'::text, 2::bigint, false::boolean, 10.2500::numeric(18,4), '2026-11-01T10:04:00Z'::timestamptz)
		)
	`

	cteSpec := query.EntitySpec{
		Columns: map[string]query.ColumnDef{
			"id":         {SQLColumn: "id", Type: query.TypeUUID, Filterable: true, Sortable: true},
			"title":      {SQLColumn: "title", Type: query.TypeText, Filterable: true, Sortable: true, Searchable: true},
			"note":       {SQLColumn: "note", Type: query.TypeText, Filterable: true, Sortable: true, Searchable: true},
			"priority":   {SQLColumn: "priority", Type: query.TypeInt64, Filterable: true, Sortable: true},
			"active":     {SQLColumn: "active", Type: query.TypeBool, Filterable: true, Sortable: true},
			"amount":     {SQLColumn: "amount", Type: query.TypeDecimal, Filterable: true, Sortable: true},
			"created_at": {SQLColumn: "created_at", Type: query.TypeTimestamptz, Filterable: true, Sortable: true},
		},
		DefaultSort:     []query.SortDefault{{Field: "created_at", Desc: true}},
		IDColumn:        "id",
		MaxPageSize:     50,
		DefaultPageSize: 10,
	}

	execIDs := func(t *testing.T, req *queryv1.QueryRequest) ([]row, *queryv1.PageInfo) {
		t.Helper()
		cq, err := query.Build(req, cteSpec)
		if err != nil {
			t.Fatalf("query.Build: %v", err)
		}

		sqlStr := fmt.Sprintf(`%s
			SELECT id, title, note, priority, active, amount::text AS amount_str, created_at
			FROM dataset
			WHERE %s
			ORDER BY %s
			LIMIT $%d`,
			cteSQL, cq.WhereSQL, cq.OrderBySQL, len(cq.Args)+1,
		)
		args := append(append([]any(nil), cq.Args...), cq.Limit+1)

		var fetched []row
		err = tm.WithinSystemTx(ctx, "q-pg-test", uuid.Nil, func(tx pgx.Tx) error {
			pgRows, err := tx.Query(ctx, sqlStr, args...)
			if err != nil {
				return err
			}
			defer pgRows.Close()
			for pgRows.Next() {
				var r row
				var amtStr string
				if err := pgRows.Scan(&r.ID, &r.Title, &r.Note, &r.Priority, &r.Active, &amtStr, &r.CreatedAt); err != nil {
					return err
				}
				r.Amount = decimal.RequireFromString(amtStr)
				fetched = append(fetched, r)
			}
			return pgRows.Err()
		})
		if err != nil {
			t.Fatalf("execute query: %v (sql=%s)", err, sqlStr)
		}

		pi := query.BuildPageInfo(len(fetched), cq.Limit, func() string {
			last := fetched[cq.Limit-1]
			vals := make([]any, len(cq.SortSpec))
			for i, s := range cq.SortSpec {
				switch s.Field {
				case "id":
					vals[i] = last.ID
				case "title":
					vals[i] = last.Title
				case "note":
					vals[i] = last.Note
				case "priority":
					vals[i] = last.Priority
				case "active":
					vals[i] = last.Active
				case "amount":
					vals[i] = last.Amount
				case "created_at":
					vals[i] = last.CreatedAt
				}
			}
			c, err := query.EncodeCursor(cq.SortSpec, vals...)
			if err != nil {
				t.Fatalf("EncodeCursor: %v", err)
			}
			return c
		})
		if len(fetched) > int(cq.Limit) {
			fetched = fetched[:cq.Limit]
		}
		return fetched, pi
	}

	// 1. Test EQ / NEQ / GT / GTE / LT / LTE / IN / CONTAINS (escaped %) / STARTS_WITH (escaped _) / IS_NULL / IS_NOT_NULL / Search
	res, _ := execIDs(t, &queryv1.QueryRequest{
		Filters: []*queryv1.FilterClause{
			{Field: "title", Operator: queryv1.FilterOperator_FILTER_OPERATOR_CONTAINS, Value: "100%"},
		},
	})
	if len(res) != 1 || res[0].ID != rows[0].ID {
		t.Fatalf("CONTAINS literal %% failed: got %+v", res)
	}

	res, _ = execIDs(t, &queryv1.QueryRequest{
		Filters: []*queryv1.FilterClause{
			{Field: "title", Operator: queryv1.FilterOperator_FILTER_OPERATOR_STARTS_WITH, Value: "alpha_"},
		},
	})
	if len(res) != 2 {
		t.Fatalf("STARTS_WITH literal _ failed: got %d rows", len(res))
	}

	res, _ = execIDs(t, &queryv1.QueryRequest{Search: `beta\slash`})
	if len(res) != 1 || res[0].ID != rows[1].ID {
		t.Fatalf("Search literal backslash failed: got %+v", res)
	}

	res, _ = execIDs(t, &queryv1.QueryRequest{
		Filters: []*queryv1.FilterClause{
			{Field: "note", Operator: queryv1.FilterOperator_FILTER_OPERATOR_IS_NULL},
		},
	})
	if len(res) != 2 {
		t.Fatalf("IS_NULL failed: got %d rows, want 2", len(res))
	}

	res, _ = execIDs(t, &queryv1.QueryRequest{
		Filters: []*queryv1.FilterClause{
			{Field: "note", Operator: queryv1.FilterOperator_FILTER_OPERATOR_IS_NOT_NULL},
			{Field: "priority", Operator: queryv1.FilterOperator_FILTER_OPERATOR_IN, Values: []string{"1", "2"}},
			{Field: "amount", Operator: queryv1.FilterOperator_FILTER_OPERATOR_GTE, Value: "50.00"},
			{Field: "active", Operator: queryv1.FilterOperator_FILTER_OPERATOR_NEQ, Value: "false"},
			{Field: "created_at", Operator: queryv1.FilterOperator_FILTER_OPERATOR_LT, Value: "2026-11-01T10:03:00Z"},
		},
	})
	if len(res) != 1 || res[0].ID != rows[0].ID {
		t.Fatalf("combined typed operators failed: got %+v", res)
	}

	res, _ = execIDs(t, &queryv1.QueryRequest{
		Filters: []*queryv1.FilterClause{
			{Field: "id", Operator: queryv1.FilterOperator_FILTER_OPERATOR_EQ, Value: rows[3].ID.String()},
			{Field: "amount", Operator: queryv1.FilterOperator_FILTER_OPERATOR_GT, Value: "200"},
			{Field: "priority", Operator: queryv1.FilterOperator_FILTER_OPERATOR_LTE, Value: "3"},
		},
	})
	if len(res) != 1 || res[0].ID != rows[3].ID {
		t.Fatalf("UUID/Decimal GT/LTE failed: got %+v", res)
	}

	// 2. Multi-sort + multi-page keyset pagination across all 5 rows (pageSize=2 -> 2 + 2 + 1)
	sorts := []*queryv1.SortClause{
		{Field: "amount", Direction: queryv1.SortDirection_SORT_DIRECTION_DESC},
		{Field: "title", Direction: queryv1.SortDirection_SORT_DIRECTION_ASC},
	}
	var collected []uuid.UUID
	cursor := ""
	for page := 0; page < 5; page++ {
		pageRows, pi := execIDs(t, &queryv1.QueryRequest{
			Sorts:    sorts,
			Cursor:   cursor,
			PageSize: 2,
		})
		for _, r := range pageRows {
			collected = append(collected, r.ID)
		}
		if !pi.GetHasNextPage() {
			break
		}
		cursor = pi.GetNextCursor()
	}
	// Expected order for (amount DESC, title ASC, id ASC):
	// 250.75: beta\slash (id ...02), gamma_item (id ...04)
	// 100.50: alpha_100% real (id ...01)
	// 50.00: alpha_normal (id ...03)
	// 10.25: delta_item (id ...05)
	wantOrder := []uuid.UUID{rows[1].ID, rows[3].ID, rows[0].ID, rows[2].ID, rows[4].ID}
	if len(collected) != len(wantOrder) {
		t.Fatalf("paginated count = %d, want %d (%v)", len(collected), len(wantOrder), collected)
	}
	for i := range wantOrder {
		if collected[i] != wantOrder[i] {
			t.Fatalf("paginated[%d] = %s, want %s (full=%v)", i, collected[i], wantOrder[i], collected)
		}
	}

	// 3. Nullable sort column cursor pagination (both ASC NULLS LAST and DESC NULLS FIRST)
	for _, dir := range []queryv1.SortDirection{queryv1.SortDirection_SORT_DIRECTION_ASC, queryv1.SortDirection_SORT_DIRECTION_DESC} {
		var seen []uuid.UUID
		cur := ""
		for p := 0; p < 5; p++ {
			pageRows, pi := execIDs(t, &queryv1.QueryRequest{
				Sorts:    []*queryv1.SortClause{{Field: "note", Direction: dir}},
				Cursor:   cur,
				PageSize: 2,
			})
			for _, r := range pageRows {
				seen = append(seen, r.ID)
			}
			if !pi.GetHasNextPage() {
				break
			}
			cur = pi.GetNextCursor()
		}
		if len(seen) != 5 {
			t.Fatalf("nullable sort dir=%v collected %d rows, want 5: %v", dir, len(seen), seen)
		}
		uniq := make(map[uuid.UUID]bool)
		for _, id := range seen {
			if uniq[id] {
				t.Fatalf("nullable sort dir=%v returned duplicate id %s", dir, id)
			}
			uniq[id] = true
		}
	}
}

func TestPostgres17_CoreFilesWithRLSPagination(t *testing.T) {
	_, tm := mustPoolAndTM(t)
	ctx := context.Background()

	userID := mustUUIDv7(t)
	tenantID := mustUUIDv7(t)
	tok := strings.ReplaceAll(tenantID.String(), "-", "")[:10]

	err := tm.WithinSystemTx(ctx, "q-seed-u-"+tok, uuid.Nil, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateUser(ctx, db.CreateUserParams{
			ID:           userID,
			Email:        fmt.Sprintf("q-%s@ygg.test", tok),
			PasswordHash: "$argon2id$v=19$m=65536,t=3,p=2$c2FsdA$aGFzaA",
			DisplayName:  "Query User",
			Locale:       "en-US",
			Timezone:     "UTC",
			IsActive:     true,
		})
		return err
	})
	if err != nil {
		t.Fatalf("create user: %v", err)
	}

	tc := txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        userID,
		TraceID:       "q-files-" + tok,
		PrincipalType: txmanager.PrincipalUser,
	}
	err = tm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		if _, err := q.CreateTenant(ctx, db.CreateTenantParams{
			ID:          tenantID,
			Slug:        "qt-" + tok,
			Name:        "Query Tenant",
			Status:      "active",
			ThemeTokens: []byte(`{}`),
		}); err != nil {
			return err
		}
		for i := 1; i <= 5; i++ {
			fid := mustUUIDv7(t)
			if _, err := q.CreateFile(ctx, db.CreateFileParams{
				ID:            fid,
				TenantID:      tenantID,
				StorageDriver: "local",
				ObjectKey:     fmt.Sprintf("q/%s/%d", tok, i),
				Filename:      fmt.Sprintf("doc-%02d.pdf", i),
				MimeType:      "application/pdf",
				SizeBytes:     int64(i * 100),
				Sha256:        strings.Repeat("a", 64),
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed files: %v", err)
	}

	fileSpec := query.EntitySpec{
		Columns: map[string]query.ColumnDef{
			"id":         {SQLColumn: "id", Type: query.TypeUUID, Filterable: true, Sortable: true},
			"filename":   {SQLColumn: "filename", Type: query.TypeText, Filterable: true, Sortable: true, Searchable: true},
			"size_bytes": {SQLColumn: "size_bytes", Type: query.TypeInt64, Filterable: true, Sortable: true},
		},
		DefaultSort:     []query.SortDefault{{Field: "size_bytes", Desc: true}},
		IDColumn:        "id",
		DefaultPageSize: 2,
		MaxPageSize:     10,
	}

	cq, err := query.Build(&queryv1.QueryRequest{
		Filters: []*queryv1.FilterClause{{
			Field:    "size_bytes",
			Operator: queryv1.FilterOperator_FILTER_OPERATOR_GTE,
			Value:    "200",
		}},
		PageSize: 2,
	}, fileSpec)
	if err != nil {
		t.Fatalf("Build core.files: %v", err)
	}

	var got []string
	err = tm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		sqlStr := fmt.Sprintf(
			"SELECT id, filename, size_bytes FROM core.files WHERE deleted_at IS NULL AND (%s) ORDER BY %s LIMIT $%d",
			cq.WhereSQL, cq.OrderBySQL, len(cq.Args)+1,
		)
		args := append(append([]any(nil), cq.Args...), cq.Limit+1)
		rows, err := tx.Query(ctx, sqlStr, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		var lastID uuid.UUID
		var lastSize int64
		count := 0
		for rows.Next() {
			var id uuid.UUID
			var fn string
			var sz int64
			if err := rows.Scan(&id, &fn, &sz); err != nil {
				return err
			}
			count++
			if count <= int(cq.Limit) {
				got = append(got, fn)
				lastID, lastSize = id, sz
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		pi := query.BuildPageInfo(count, cq.Limit, func() string {
			c, err := query.EncodeCursor(cq.SortSpec, lastSize, lastID)
			if err != nil {
				t.Fatalf("EncodeCursor: %v", err)
			}
			return c
		})
		if !pi.GetHasNextPage() || pi.GetNextCursor() == "" {
			return fmt.Errorf("expected next page for core.files")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("query core.files page 1: %v", err)
	}
	if len(got) != 2 || got[0] != "doc-05.pdf" || got[1] != "doc-04.pdf" {
		t.Fatalf("unexpected page 1 core.files: %v", got)
	}
}
