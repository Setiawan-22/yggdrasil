package notify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"text/template"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const defaultTemplateLocale = "en-US"

// ResolveAndRenderTemplate resolves an active notification template (preferring tenant
// override over global default, and requested locale over en-US fallback) and renders
// its subject and body using vars.
func ResolveAndRenderTemplate(
	ctx context.Context,
	tx pgx.Tx,
	tenantID uuid.UUID,
	templateKey string,
	channel Channel,
	locale string,
	vars map[string]any,
) (title, body string, found bool, err error) {
	if tx == nil {
		return "", "", false, errors.New("notify: tx is required")
	}
	normKey := strings.TrimSpace(templateKey)
	if normKey == "" {
		return "", "", false, nil
	}
	normLocale := strings.TrimSpace(locale)
	if normLocale == "" {
		normLocale = defaultTemplateLocale
	}

	tplRow, qErr := db.New(tx).ResolveNotificationTemplate(ctx, db.ResolveNotificationTemplateParams{
		TemplateKey: normKey,
		Channel:     string(channel),
		Locale:      normLocale,
		TenantID:    uuid.NullUUID{UUID: tenantID, Valid: tenantID != uuid.Nil},
	})
	if qErr != nil {
		if errors.Is(qErr, pgx.ErrNoRows) {
			return "", "", false, nil
		}
		return "", "", false, fmt.Errorf("notify: resolve template %q: %w", normKey, qErr)
	}

	renderedSubject, err := executeTemplate("subject", tplRow.SubjectTpl, vars)
	if err != nil {
		return "", "", true, err
	}
	renderedBody, err := executeTemplate("body", tplRow.BodyTpl, vars)
	if err != nil {
		return "", "", true, err
	}
	return renderedSubject, renderedBody, true, nil
}

func validateTemplateText(field, src string) error {
	if _, err := template.New(field).Option("missingkey=zero").Parse(src); err != nil {
		return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   field,
			Code:    "INVALID_TEMPLATE",
			I18NKey: "err.notify.invalid_template",
		}).WithCause(err)
	}
	return nil
}

func executeTemplate(name, src string, vars map[string]any) (string, error) {
	if src == "" {
		return "", nil
	}
	tpl, err := template.New(name).Option("missingkey=zero").Parse(src)
	if err != nil {
		return "", errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   name,
			Code:    "INVALID_TEMPLATE",
			I18NKey: "err.notify.invalid_template",
		}).WithCause(err)
	}
	if vars == nil {
		vars = map[string]any{}
	}
	var out bytes.Buffer
	if err := tpl.Execute(&out, vars); err != nil {
		return "", fmt.Errorf("notify: render template %s: %w", name, err)
	}
	return out.String(), nil
}
