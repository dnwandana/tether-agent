package backup

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/dnwandana/tether-agent/internal/security"
)

func TestCreateNamesShortSecrets(t *testing.T) {
	t.Cleanup(security.ResetPolicy)
	// SMTP_PIN is a name of exec_secrets, so it is a secret name.
	security.UpdatePolicy(func(p *security.Policy) { p.BoundSecrets = []string{"SMTP_PIN"} })
	dir, _ := newDataDir(t)
	opts := createOpts(dir)
	opts.DotEnv = map[string]string{
		"SMTP_PIN":       "1234",
		"DB_PASSWORD":    "pw-4711",
		"PORT":           "8080",
		"ADMIN_USER":     "admin",
		"ROOT_PASSWORD":  "admin",
		"TZ":             "UTC",
		"OPENAI_API_KEY": createSecret,
	}
	// OPENAI_API_KEY has a long value in .env and a short value in the process.
	opts.Environ = []string{"GH_TOKEN=tok-77", "HOME=/root", "LONG_TOKEN=a-long-token-0123456789",
		"OPENAI_API_KEY=old-key", "DB_PASSWORD=pw-0815"}
	res, err := Create(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"DB_PASSWORD", "GH_TOKEN", "OPENAI_API_KEY", "ROOT_PASSWORD", "SMTP_PIN"}; !slices.Equal(res.ShortSecrets, want) {
		t.Fatalf("got %v, want %v", res.ShortSecrets, want)
	}
	// The manifest does not record the list.
	m, err := json.Marshal(res.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range res.ShortSecrets {
		if strings.Contains(string(m), name) {
			t.Fatalf("the manifest names %s", name)
		}
	}
	// A backup with no short secret has an empty list.
	opts.OutPath = "-"
	opts.Stdout = &strings.Builder{}
	opts.DotEnv, opts.Environ = map[string]string{"OPENAI_API_KEY": createSecret, "PORT": "8080"}, nil
	if res, err = Create(ctx, opts); err != nil || len(res.ShortSecrets) != 0 {
		t.Fatal(err, res)
	}
}
