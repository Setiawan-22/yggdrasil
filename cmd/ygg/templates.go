package main

const appGoModTemplate = `module {{.Module}}

go 1.26.0

require (
	connectrpc.com/connect/v2 v2.0.2
	github.com/Setiawan-22/yggdrasil v0.1.0
	github.com/google/uuid v1.6.0
	github.com/jackc/pgx/v5 v5.11.0
)
`

const appEmbedGoTemplate = `package {{.PkgIdent}}

import (
	"embed"
	"io/fs"
)

//go:embed all:ui/build
var embeddedUI embed.FS

// UIFS returns the embedded static SvelteKit build filesystem.
func UIFS() (fs.FS, error) {
	return fs.Sub(embeddedUI, "ui/build")
}
`

const appMainGoTemplate = `package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	{{.PkgIdent}} "{{.Module}}"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/Setiawan-22/yggdrasil/kernel/uischema"
	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	logger := obs.NewLogger(os.Stdout, slog.LevelInfo)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dsn := envOrDefault("DATABASE_URL", "postgres://ygg_app:ygg_app_dev_password@127.0.0.1:5432/yggdrasil?sslmode=disable")
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		logger.Error("failed to connect postgres", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	tm, err := txmanager.New(pool, logger)
	if err != nil {
		logger.Error("failed to initialize txmanager", "error", err)
		os.Exit(1)
	}

	jwtSecret, err := resolveJWTSecret(logger)
	if err != nil {
		logger.Error("invalid jwt secret configuration", "error", err)
		os.Exit(1)
	}

	cedarEng, err := iam.NewCedarEngine(iam.DefaultCorePolicies(), iam.WithCoreSchema())
	if err != nil {
		logger.Error("failed to initialize cedar engine", "error", err)
		os.Exit(1)
	}

	authSvc, err := iam.NewAuthService(iam.AuthServiceConfig{
		TxManager: tm,
		Cedar:     cedarEng,
		JWTSecret: jwtSecret,
		Logger:    logger,
	})
	if err != nil {
		logger.Error("failed to initialize auth service", "error", err)
		os.Exit(1)
	}

	uiFS, err := {{.PkgIdent}}.UIFS()
	if err != nil {
		logger.Error("failed to load embedded ui", "error", err)
		os.Exit(1)
	}

	application, err := app.New(app.Config{
		AppName:        "{{.AppName}}",
		ServerVersion:  "0.1.0",
		AllowedOrigins: []string{"http://127.0.0.1:5173", "http://localhost:5173"},
		TxManager:      tm,
		Cedar:          cedarEng,
		AuthConfig: &iam.AuthConfig{
			TxManager: tm,
			JWTSecret: jwtSecret,
			Logger:    logger,
		},
		AuthService:    authSvc,
		SchemaRegistry: uischema.NewRegistry(),
		UIFS:           uiFS,
		Logger:         logger,
	})
	if err != nil {
		logger.Error("failed to initialize app", "error", err)
		os.Exit(1)
	}

	addr := envOrDefault("LISTEN_ADDR", "127.0.0.1:8080")
	if err := app.Run(ctx, app.RunConfig{
		Addr:         addr,
		Version:      "0.1.0",
		DrainTimeout: 15 * time.Second,
		Logger:       logger,
		App:          application,
	}); err != nil {
		logger.Error("server exited with error", "error", err)
		os.Exit(1)
	}
}

func resolveJWTSecret(logger *slog.Logger) ([]byte, error) {
	if raw := os.Getenv("YGG_JWT_SECRET"); raw != "" {
		return []byte(raw), nil
	}
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return nil, err
	}
	logger.Warn("YGG_JWT_SECRET not set; generated ephemeral dev signing key")
	return []byte(hex.EncodeToString(buf[:])), nil
}

func envOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
`

const appBufYamlTemplate = `version: v2
modules:
  - path: proto
deps:
  - buf.build/bufbuild/protovalidate
lint:
  use:
    - STANDARD
breaking:
  use:
    - FILE
`

const appBufGenYamlTemplate = `version: v2
managed:
  enabled: true
  override:
    - file_option: go_package_prefix
      value: {{.Module}}/gen/go
  disable:
    - file_option: go_package
      module: buf.build/bufbuild/protovalidate
plugins:
  - remote: buf.build/protocolbuffers/go
    out: gen/go
    opt: paths=source_relative
  - remote: buf.build/connectrpc/go
    out: gen/go
    opt: paths=source_relative
  - remote: buf.build/bufbuild/es
    out: gen/ts
    include_imports: true
    opt:
      - target=ts
      - import_extension=none
      - erasable_syntax=true
`

const appSqlcYamlTemplate = `version: "2"
sql:
  - engine: "postgresql"
    queries: "sql/queries"
    schema: "migrations"
    gen:
      go:
        package: "db"
        out: "gen/db"
        sql_package: "pgx/v5"
        emit_interface: false
`

const appDockerComposeTemplate = `services:
  postgres:
    image: postgres:17-alpine
    restart: unless-stopped
    ports:
      - "127.0.0.1:5432:5432"
    environment:
      POSTGRES_USER: ${POSTGRES_USER:-ygg_migrator}
      POSTGRES_PASSWORD: ${POSTGRES_PASSWORD:-ygg_migrator_dev_password}
      POSTGRES_DB: ${POSTGRES_DB:-yggdrasil}
    volumes:
      - ygg_pgdata:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U ${POSTGRES_USER:-ygg_migrator} -d ${POSTGRES_DB:-yggdrasil}"]
      interval: 2s
      timeout: 3s
      retries: 15

  mailpit:
    image: axllent/mailpit:v1.21
    restart: unless-stopped
    ports:
      - "127.0.0.1:1025:1025"
      - "127.0.0.1:8025:8025"

volumes:
  ygg_pgdata:
`

const appGitignoreTemplate = `bin/
ui/node_modules/
ui/.svelte-kit/
ui/build/*
!ui/build/index.html
.ygg-tmp/
`

const uiPackageJSONTemplate = `{
  "name": "{{.AppName}}-ui",
  "private": true,
  "version": "0.1.0",
  "type": "module",
  "scripts": {
    "dev": "vite dev --port 5173 --strictPort",
    "build": "vite build",
    "preview": "vite preview --port 5173 --strictPort",
    "check": "svelte-kit sync && svelte-check --tsconfig ./tsconfig.json --fail-on-warnings"
  },
  "dependencies": {
    "@bufbuild/protobuf": "^2.17.0",
    "@connectrpc/connect": "^2.3.0",
    "@connectrpc/connect-web": "^2.3.0"
  },
  "devDependencies": {
    "@sveltejs/adapter-static": "^3.0.11",
    "@sveltejs/kit": "^2.70.4",
    "@sveltejs/vite-plugin-svelte": "^7.3.1",
    "@tailwindcss/vite": "^4.3.5",
    "svelte": "^5.57.3",
    "svelte-check": "^4.7.8",
    "tailwindcss": "^4.3.5",
    "typescript": "^6.0.0",
    "vite": "^8.3.8"
  }
}
`

const uiSvelteConfigTemplate = `import adapter from "@sveltejs/adapter-static";
import { vitePreprocess } from "@sveltejs/vite-plugin-svelte";

/** @type {import('@sveltejs/kit').Config} */
const config = {
  preprocess: vitePreprocess(),
  kit: {
    adapter: adapter({
      pages: "build",
      assets: "build",
      fallback: "index.html",
      precompress: false,
      strict: false,
    }),
    alias: {
      $gen: "../gen/ts",
    },
    typescript: {
      config: (tsconfig) => {
        tsconfig.compilerOptions ??= {};
        tsconfig.compilerOptions.paths ??= {};
        tsconfig.compilerOptions.paths["@bufbuild/protobuf"] = [
          "../node_modules/@bufbuild/protobuf/dist/esm/index.d.ts",
        ];
        tsconfig.compilerOptions.paths["@bufbuild/protobuf/codegenv2"] = [
          "../node_modules/@bufbuild/protobuf/dist/esm/codegenv2/index.d.ts",
        ];
        tsconfig.compilerOptions.paths["@bufbuild/protobuf/wkt"] = [
          "../node_modules/@bufbuild/protobuf/dist/esm/wkt/index.d.ts",
        ];
        return tsconfig;
      },
    },
  },
};

export default config;
`

const uiViteConfigTemplate = `import { fileURLToPath } from "node:url";
import { sveltekit } from "@sveltejs/kit/vite";
import tailwindcss from "@tailwindcss/vite";
import { defineConfig } from "vite";

export default defineConfig({
  plugins: [tailwindcss(), sveltekit()],
  resolve: {
    alias: [
      {
        find: "@bufbuild/protobuf/codegenv2",
        replacement: fileURLToPath(
          new URL("./node_modules/@bufbuild/protobuf/dist/esm/codegenv2/index.js", import.meta.url),
        ),
      },
      {
        find: "@bufbuild/protobuf/wkt",
        replacement: fileURLToPath(
          new URL("./node_modules/@bufbuild/protobuf/dist/esm/wkt/index.js", import.meta.url),
        ),
      },
      {
        find: /^@bufbuild\/protobuf$/,
        replacement: fileURLToPath(
          new URL("./node_modules/@bufbuild/protobuf/dist/esm/index.js", import.meta.url),
        ),
      },
    ],
  },
  server: {
    port: 5173,
    strictPort: true,
    fs: {
      allow: [".."],
    },
    proxy: {
      "^/ygg\\.": {
        target: "http://127.0.0.1:8080",
        changeOrigin: true,
      },
      "/api": {
        target: "http://127.0.0.1:8080",
        changeOrigin: true,
      },
      "/healthz": {
        target: "http://127.0.0.1:8080",
        changeOrigin: true,
      },
      "/readyz": {
        target: "http://127.0.0.1:8080",
        changeOrigin: true,
      },
      "/metrics": {
        target: "http://127.0.0.1:8080",
        changeOrigin: true,
      },
    },
  },
});
`

const uiTsconfigTemplate = `{
  "extends": "./.svelte-kit/tsconfig.json",
  "compilerOptions": {
    "strict": true,
    "allowJs": false,
    "checkJs": false,
    "esModuleInterop": true,
    "forceConsistentCasingInFileNames": true,
    "resolveJsonModule": true,
    "skipLibCheck": true,
    "sourceMap": true,
    "moduleResolution": "bundler"
  }
}
`

const uiAppHTMLTemplate = `<!doctype html>
<html lang="en">
  <head>
    <meta charset="utf-8" />
    <meta name="viewport" content="width=device-width, initial-scale=1" />
    <title>{{.AppName}}</title>
    %sveltekit.head%
  </head>
  <body class="bg-ygg-bg text-ygg-text antialiased">
    <div style="display: contents">%sveltekit.body%</div>
  </body>
</html>
`

const uiAppCSSTemplate = `@import "tailwindcss";

:root {
  --ygg-bg: #F8F9F8;
  --ygg-surface: #FFFFFF;
  --ygg-primary: #1B7A4A;
  --ygg-primary-fg: #FFFFFF;
  --ygg-text: #111814;
  --ygg-border: #DCE2DE;
}
`

const uiLayoutTSTemplate = `export const ssr = false;
export const prerender = false;
`

const uiPageSvelteTemplate = `<script lang="ts">
  const appName = "{{.AppName}}";
</script>

<main class="mx-auto max-w-3xl p-8">
  <h1 class="text-2xl font-semibold">{appName}</h1>
  <p class="mt-2 text-sm opacity-80">Powered by Yggdrasil Engine</p>
</main>
`

const uiBuildStubHTMLTemplate = `<!doctype html>
<html lang="en">
  <head>
    <meta charset="utf-8" />
    <title>{{.AppName}}</title>
  </head>
  <body>
    <p>{{.AppName}} static UI stub. Run ygg build to compile SvelteKit SPA.</p>
  </body>
</html>
`

const moduleProtoTemplate = `syntax = "proto3";

package {{.ModuleName}}.v1;

import "buf/validate/validate.proto";
import "google/protobuf/timestamp.proto";
import "ygg/query/v1/query.proto";
import "ygg/ui/v1/options.proto";

message {{.PascalName}} {
  string id = 1 [(ygg.ui.v1.field) = {
    label: "ID"
    i18n_key: "{{.ModuleName}}.fields.id"
    widget: "text"
    order: 1
    group: "general"
    readonly: true
    hidden: true
  }];

  string name = 2 [
    (buf.validate.field).required = true,
    (buf.validate.field).string = {
      min_len: 1
      max_len: 120
    },
    (ygg.ui.v1.field) = {
      label: "Name"
      i18n_key: "{{.ModuleName}}.fields.name"
      widget: "text"
      order: 10
      group: "general"
      required: true
      width: 240
      sortable: true
      filterable: true
    }
  ];

  int64 version = 3 [(ygg.ui.v1.field) = {
    label: "Version"
    i18n_key: "{{.ModuleName}}.fields.version"
    widget: "number"
    order: 90
    group: "meta"
    readonly: true
    hidden: true
  }];

  google.protobuf.Timestamp created_at = 4 [(ygg.ui.v1.field) = {
    label: "Created At"
    i18n_key: "{{.ModuleName}}.fields.created_at"
    widget: "datetime"
    order: 100
    group: "meta"
    readonly: true
    width: 180
    sortable: true
  }];
}

message Create{{.PascalName}}Request {
  {{.PascalName}} item = 1 [(buf.validate.field).required = true];
}

message Create{{.PascalName}}Response {
  {{.PascalName}} item = 1;
}

message List{{.PascalName}}sRequest {
  ygg.query.v1.QueryRequest query = 1;
}

message List{{.PascalName}}sResponse {
  repeated {{.PascalName}} items = 1;
  ygg.query.v1.PageInfo page_info = 2;
}

service {{.PascalName}}Service {
  rpc Create{{.PascalName}}(Create{{.PascalName}}Request) returns (Create{{.PascalName}}Response);
  rpc List{{.PascalName}}s(List{{.PascalName}}sRequest) returns (List{{.PascalName}}sResponse);
}
`

const moduleMigrationSQLTemplate = `-- 001_init.sql for module {{.ModuleName}}
CREATE SCHEMA IF NOT EXISTS {{.ModuleName}};

CREATE TABLE IF NOT EXISTS {{.ModuleName}}.records (
  id UUID PRIMARY KEY DEFAULT core.uuidv7(),
  tenant_id UUID NOT NULL,
  name TEXT NOT NULL,
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  created_by UUID,
  updated_by UUID,
  deleted_at TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_{{.ModuleName}}_records_tenant_active
  ON {{.ModuleName}}.records (tenant_id, created_at DESC)
  WHERE deleted_at IS NULL;

CREATE TRIGGER trg_{{.ModuleName}}_records_touch
  BEFORE UPDATE ON {{.ModuleName}}.records
  FOR EACH ROW EXECUTE FUNCTION core.touch_version_and_updated_at();

ALTER TABLE {{.ModuleName}}.records ENABLE ROW LEVEL SECURITY;
ALTER TABLE {{.ModuleName}}.records FORCE ROW LEVEL SECURITY;

CREATE POLICY tenant_isolation ON {{.ModuleName}}.records
  FOR ALL
  USING (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid)
  WITH CHECK (tenant_id = NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid);

CREATE TRIGGER audit_{{.ModuleName}}_records
  AFTER INSERT OR UPDATE OR DELETE ON {{.ModuleName}}.records
  FOR EACH ROW EXECUTE FUNCTION core.audit_trigger_func();

GRANT USAGE ON SCHEMA {{.ModuleName}} TO ygg_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON {{.ModuleName}}.records TO ygg_app;
`

const moduleSQLQueriesTemplate = `-- name: Create{{.PascalName}}Record :one
INSERT INTO {{.ModuleName}}.records (
  id, tenant_id, name, created_by, updated_by
) VALUES (
  $1, $2, $3, $4, $4
)
RETURNING *;

-- name: Get{{.PascalName}}Record :one
SELECT *
FROM {{.ModuleName}}.records
WHERE id = $1
  AND deleted_at IS NULL;

-- name: SoftDelete{{.PascalName}}Record :execrows
UPDATE {{.ModuleName}}.records
SET deleted_at = now(),
    updated_by = $3
WHERE id = $1
  AND version = $2
  AND deleted_at IS NULL;
`

const moduleGoTemplate = `package {{.ModuleName}}

import (
	"context"
	"log/slog"
	"net/http"

	connect "connectrpc.com/connect/v2"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
)

// Module implements app.Module for the {{.ModuleName}} domain module.
type Module struct {
	logger *slog.Logger
}

var _ app.Module = (*Module)(nil)

// New constructs a {{.ModuleName}} Module.
func New(logger *slog.Logger) *Module {
	return &Module{logger: logger}
}

// Name returns the unique module identifier.
func (m *Module) Name() string {
	return "{{.ModuleName}}"
}

// RegisterRoutes mounts module HTTP and ConnectRPC handlers.
func (m *Module) RegisterRoutes(_ *http.ServeMux, _ *connect.Server) error {
	return nil
}

// Start initializes module background resources.
func (m *Module) Start(_ context.Context) error {
	return nil
}

// Stop gracefully shuts down module resources.
func (m *Module) Stop(_ context.Context) error {
	return nil
}
`
