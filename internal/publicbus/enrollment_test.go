package publicbus

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

type enrollmentAuth struct{ manage bool }

func (auth enrollmentAuth) Session(context.Context, string) (Session, error) {
	return Session{ApplicationID: "public_bus", UserID: "dispatcher", Tenant: "alpha", Resource: "public-bus-config", Permissions: map[string]bool{"read": true, "manage": auth.manage}, ExpiresAt: time.Now().Add(time.Hour), InboxPrefix: "_INBOX.operator"}, nil
}

func TestOperatorEnrollmentAfterInitialization(t *testing.T) {
	app := testApp(t, "demo")
	ctx := context.Background()
	if err := app.Bootstrap(ctx, Bootstrap{Sources: []Source{{ID: "feed", Kind: "feed", Purpose: "demo", Enabled: true, MaxAgeSeconds: 90}}}); err != nil {
		t.Fatal(err)
	}
	state, _ := app.Store.State(ctx)
	secret := "a-random-operator-generated-token"
	payload, _ := json.Marshal(Reporter{ID: "phone1", TokenHash: SecretHash(secret)})
	req := Request{Version: 1, ID: "enroll1", Session: "operator", Revision: &state.Revision, Payload: payload}
	app.Authorizer = enrollmentAuth{}
	if res := app.Handle(ctx, "enroll_reporter", req, "_INBOX.operator.reply"); res.OK || res.Error.Code != "forbidden" {
		t.Fatalf("read-only operator enrolled phone: %#v", res)
	}
	app.Authorizer = enrollmentAuth{manage: true}
	res := app.Handle(ctx, "enroll_reporter", req, "_INBOX.operator.reply")
	if !res.OK || res.Revision != state.Revision+1 {
		t.Fatalf("enrollment failed: %#v", res)
	}
	if saved := app.reporters["phone1"]; !saved.Enabled || saved.TokenHash != SecretHash(secret) || saved.SourceID != "mobile_demo" {
		t.Fatalf("bad enrollment: %#v", saved)
	}
	stored, err := app.Store.Values(ctx, "reporter")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stored["phone1"]), "vehicle_id") {
		t.Fatal("enrollment has a permanent bus")
	}
	if source := app.sources["mobile_demo"]; !source.RequireAssignment || source.Purpose != "demo" || !source.Enabled {
		t.Fatalf("bad mobile source: %#v", source)
	}
	// Both lost-response retries and a later browser request with the same token
	// preserve credentials; different credentials cannot overwrite a phone.
	if retry := app.Handle(ctx, "enroll_reporter", req, "_INBOX.operator.reply"); !retry.OK || retry.Revision != res.Revision {
		t.Fatalf("non-idempotent retry: %#v", retry)
	}
	req.ID = "enroll2"
	req.Revision = &res.Revision
	res = app.Handle(ctx, "enroll_reporter", req, "_INBOX.operator.reply")
	if !res.OK {
		t.Fatalf("same-token retry failed: %#v", res)
	}
	req.ID = "replace"
	req.Revision = &res.Revision
	req.Payload = json.RawMessage(`{"id":"phone1","vehicle_id":"bus2","token_hash":"` + SecretHash("other") + `"}`)
	if replaced := app.Handle(ctx, "enroll_reporter", req, "_INBOX.operator.reply"); replaced.OK {
		t.Fatal("existing enrollment was replaced")
	}
	if w := driverCall(t, app, "GET", "/api/driver/bootstrap", "phone1", secret, nil); w.Code == 401 || w.Code == 403 {
		t.Fatalf("new credentials not accepted: %d", w.Code)
	}
	status := app.Handle(ctx, "get_status", Request{Version: 1, ID: "status", Session: "operator"}, "_INBOX.operator.reply")
	raw, _ := json.Marshal(status)
	if strings.Contains(string(raw), "token_hash") || strings.Contains(string(raw), secret) {
		t.Fatal("status exposes credentials")
	}
	rows, err := app.Store.DB.QueryContext(ctx, `SELECT data FROM config_audit UNION ALL SELECT result_json FROM mutation_result`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var saved string
		if err := rows.Scan(&saved); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(saved, secret) {
			t.Fatal("raw token persisted in audit or retry records")
		}
	}
}

func TestEnrollmentRejectsInvalidCredentials(t *testing.T) {
	app := testApp(t, "production")
	app.Authorizer = enrollmentAuth{manage: true}
	for _, input := range []Reporter{
		{ID: "phone", TokenHash: "not-a-hash"},
		{ID: "bad phone", TokenHash: SecretHash("token")},
		{ID: strings.Repeat("b", 129), TokenHash: SecretHash("token")},
		{ID: "phone", SourceID: "missing", TokenHash: SecretHash("token")},
	} {
		state, _ := app.Store.State(context.Background())
		raw, _ := json.Marshal(input)
		res := app.Handle(context.Background(), "enroll_reporter", Request{Version: 1, ID: "invalid", Session: "operator", Revision: &state.Revision, Payload: raw}, "_INBOX.operator.reply")
		if res.OK {
			t.Fatalf("invalid enrollment accepted: %#v", input)
		}
	}
	if len(app.reporters) != 0 || len(app.sources) != 0 {
		t.Fatal("rejected enrollment left configuration behind")
	}
}
