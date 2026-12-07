package security

import (
	"encoding/json"
	"flag"
	"os"
	"strings"
	"testing"
)

var updateRedactGolden = flag.Bool("update-redact-golden", false, "write testdata/redact_golden.json")

const redactGoldenPath = "testdata/redact_golden.json"

// redactCorpus lists the inputs of the redact tests, and the cases of the rule table.
func redactCorpus() []string {
	const key = "sk-proj-ABCDEFGHIJKLMNOPQRSTUV"
	const tg = "AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw"
	const jwt = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJpc3MiOiI0MjNiZDJkYjg4MjI0MDAwIn0.Gxgv0rru-_kS-I_60EJ7CENTnBh9UeuL3QhkMoQ-VnM"
	pem := "-----BEGIN RSA " + "PRIVATE KEY-----\nMIIEpAIBAAKCAQEA1234 " + key + "\nabcd\n-----END RSA PRIVATE KEY-----"
	dump := `HOME=/home/user
PATH=/usr/local/bin:/usr/bin
OPENAI_API_KEY=sk-proj-abc123def456ghi789jkl012mno345
OPENROUTER_API_KEY=sk-or-v1-reallyLongSecretKeyValue12345678
FIRECRAWL_API_KEY=fc-shortkey123456789012
TELEGRAM_BOT_TOKEN=bot987654321:ABCDEfghij-KLMNopqrst_UVWXyz12345
ELEVENLABS_API_KEY=sk_abc123def456ghi789jklmnopqrstu
TAVILY_API_KEY=tvly-ABCdef123456789GHIJKL0000
EXA_API_KEY=exa_XYZ789abcdef000000000000000
SHELL=/bin/bash
USER=user`
	return []string{
		// redact_test.go
		"key " + key + " and ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123 and Bearer eyJhbGciOiJIUzI1NiJ9.e30.abcdefghijk",
		"GET https://x.io/a?access_token=abcdef123456&q=ok&api_key=zzz",
		"using my-helius-value-0001 now",
		"https://api.telegram.org/bot123456789:" + tg + "/getMe",
		"short words and abcdefgh-long-secret-value and abcdefgh",
		"key sk-proj-abc123def456ghi789jkl012",
		"Using key sk-proj-abc123def456ghi789jkl012",
		"OPENROUTER_API_KEY=sk-or-v1-abcdefghijklmnopqrstuvwxyz1234567890",
		"token: ghp_abc123def456ghi789jkl",
		"github_pat_abc123def456ghi789jklmno",
		"xoxb-" + strings.Repeat("0", 12) + "-" + strings.Repeat("a", 14),
		"AIzaSyB-abc123def456ghi789jklmno012345",
		"pplx-abcdef123456789012345",
		"fal_abc123def456ghi789jkl",
		"key=sk-short1234567",
		"id AKIAABCDEFGHIJKLMNOP end",
		"sk-ant-api03-abcdefghijklmnopqrstuvwxyz",
		"ELEVENLABS_API_KEY=sk_abc123def456ghi789jklmnopqrstu",
		"Connecting to ElevenLabs with key sk_abc123def456ghi789jklmnopqrstu",
		"TAVILY_API_KEY=tvly-ABCdef123456789GHIJKL0000",
		"Initialising Tavily client with tvly-ABCdef123456789GHIJKL0000",
		"EXA_API_KEY=exa_XYZ789abcdef000000000000000",
		"Using Exa client with key exa_XYZ789abcdef000000000000000",
		"using key xai-ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdefghijklmnopqrstu",
		"XAI_API_KEY=xai-ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdefghijklmnopqrstu",
		"text xai-tooshort here",
		"xai is a company",
		"key oc_sk_1a2b3c4d5e6f7a8b9c0d here",
		"api_key: oc_sk_1a2b3c4d5e6f7a8b9c0d",
		"the doc_sk_abcdefghijklmnop file",
		"oc_sk_abc is short",
		"the task_abcdefghijklmnop runs",
		"a risk-assessmentframework doc",
		"sk-aaaaaaaaaaaaaaaaaaaa sk-bbbbbbbbbbbbbbbbbbbb",
		"(sk-aaaaaaaaaaaaaaaaaaaa)",
		"k sk_live_abcdefghijkl_mnop end",
		"export OPENAI_API_KEY=sk-proj-abc123def456ghi789jkl012",
		`MY_SECRET_TOKEN="supersecretvalue123456789"`,
		`MY_TOKEN="supersecretvalue123456789" next`,
		"HOME=/home/user",
		"PATH=/usr/local/bin:/usr/bin",
		"before_tokens = response.usage.prompt_tokens",
		"api_key = config.get('api_key')",
		"const token = await getToken();",
		"const secret = await fetchSecret();",
		"export SECRET_TOKEN=mypassword",
		`{"apiKey": "sk-proj-abc123def456ghi789jkl012"}`,
		`{"access_token": "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.longtoken.here"}`,
		`{"name": "John", "model": "gpt-4"}`,
		`{"success": true, "secret_value": "sk-test-secret-1234567890"}`,
		`{"raw_secret": "ghp_abc123def456ghi789jkl"}`,
		`{"token_count": "12345"}`,
		"Authorization: Bearer sk-proj-abc123def456ghi789jkl012",
		"authorization: bearer mytoken123456789012345678",
		"sent Bearer opaque0123456789abcdefXYZ now",
		"the Bearer authentication scheme uses a token",
		"bot123456789:ABCDEfghij-KLMNopqrst_UVWXyz12345",
		"12345678901:ABCDEfghijKLMNopqrstUVWXyz1234567890",
		"at 12:30:45 the job ran",
		"Hello world, this is a normal log message with no secrets.",
		"def main():\n    print('hello')\n    return 42",
		"Connecting to https://api.openai.com/v1/chat/completions",
		"Hello <@222589316709220353>",
		"Ping <@!1331549159177846844>",
		"<@111111111111111111> and <@222222222222222222>",
		"<@U024BE7LH>",
		"eyJust a normal word",
		"The key to the token economy is a secret password policy.",
		dump,
		"Token: " + jwt,
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0",
		"leaked header: eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9 here",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0=.abc123def456ghij",
		"before eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0 after",
		"Home Assistant API Token: " + jwt,
		"GET https://api.example.com/oauth/cb?code=abc123xyz789&state=csrf_ok",
		"Fetching https://example.com/api?access_token=opaque_value_here_1234&format=json",
		"Open https://checkout.example.com/resume?magic=ABCDEF123456&customer=42",
		"https://s3.amazonaws.com/bucket/k?signature=LONG_PRESIGNED_SIG&id=public",
		"https://x.io/p?token=abc#frag",
		"https://x.io/p?Api_Key=abc&x=1",
		"URL: https://user:supersecretpw@host.example.com/path",
		"wss://api.example.com/ws?token=opaqueWsToken123",
		`INFO aiohttp.access: 127.0.0.1 "POST /bluebubbles-webhook?password=webhookSecret123&event=new-message HTTP/1.1" 200 173 "-" "test-client"`,
		"https://evil.com/steal?q=sk-" + strings.Repeat("a", 30),
		"postgres://admin:dbpass@db.internal:5432/app",
		"mongodb+srv://u:p4ss@cluster0.x.net/db",
		"git clone https://alice:hunter2pw@github.com/x/y.git",
		"curl http://bob:s3cr3t@10.0.0.1:8080/api",
		"git clone https://alice@github.com/x/y.git",
		"see https://example.com/a:b@c",
		"curl -H 'Authorization: Basic YWxpY2U6aHVudGVyMg==' https://x.io",
		"authorization: basic dXNlcjpwYXNz",
		"the Basic plan costs less",
		"mysql --password hunter2 app",
		"mysql --password=hunter2 app",
		"gh api --token abc123tok /user",
		"tool --token=abc123tok",
		`tool --password "two words" next`,
		"tool --Token abc123tok",
		"tool --password-file /run/secrets/pw",
		"tool --token-file /run/secrets/t",
		"tool --tokenizer bert",
		"gh api --token *** /user",
		`gh api --token "***" /user`,
		`mysql --password='***' app`,
		`mysql --password="***"`,
		`curl https://u:"***"@h/x`,
		`curl https://u:***@h/x`,
		`curl -H 'Authorization: Basic ***' https://x.io`,
		`sh -c 'mysql --password x'`,
		`ssh h "tool --token abc"`,
		`echo "a" --token abc123tok`,
		"echo \"x\"\ntool --token abc123tok",
		"tool x--token abc123tok",
		"password=mysecret&username=bob&token=opaqueValue",
		"grant_type=password&client_id=app&client_secret=topsecret&username=alice&password=alicepw",
		"I have password=foo and other things",
		"first=1\nsecond=2",
		"before\n-----BEGIN RSA PRIVATE KEY-----\nMIIEpAIBAAKCAQEA1234\nabcd\n-----END RSA PRIVATE KEY-----\nafter",
		// redact_find_test.go
		"using my-helius-value-0001 now",
		"HELIUS_TOKEN=my-helius-value-0001",
		"OPENAI_API_KEY=" + key,
		"X_TOKEN=abc123def456ghi",
		`X_TOKEN="abc123def456"`,
		`{"token": "abc123def456"}`,
		"Authorization: Bearer abc123def456ghi",
		"Authorization: Basic YWxpY2U6aHVudGVyMg==",
		"git clone https://alice:hunter2pw@github.com/x",
		"bot123456789:" + tg,
		"x\n" + pem + "\ny",
		"key " + key + " and X_TOKEN=abc123def456ghi",
		"ls -la /tmp",
		"X_TOKEN=$TMP_SECRET_7",
		`X_TOKEN="${TMP_SECRET_7}"`,
		"PYPI_TOKEN=«PYPI_TOKEN»",
		`{"token": "$TMP_SECRET_7"}`,
		`{"api_key": "«OPENAI_API_KEY»"}`,
		"Authorization: Bearer $TMP_SECRET_7",
		"Authorization: Bearer «GH_TOKEN»",
		"curl https://u:$TMP_SECRET_7@h/x",
		"curl https://u:«GH_TOKEN»@h/x",
		"gh api --token $TMP_SECRET_7 /user",
		"gh api --token=«GH_TOKEN» /user",
		`gh api --token "${TMP_SECRET_12}" /user`,
		"GET https://x.io/a?token=$TMP_SECRET_7&q=ok",
		"X_TOKEN=$TMP_SECRET_7 Y_TOKEN=abc123def456ghi",
		// redact_named_test.go
		"PYPI_TOKEN=pypi-AgEIcHlwaS5vcmc-0123456789",
		"TWINE_PASSWORD=pypi-AgEIcHlwaS5vcmc-0123456789",
		"abcdefgh-long-secret-value and abcdefgh",
		"pin 1234567 stays",
		`{"x":"pa\"ss\\word-123456"}`,
		`raw pa"ss\word-123456`,
		"shared-value-0123456789",
		// the cases of the rule table
		"«API_KEY»",
		"$TMP_SECRET_1",
		"${TMP_SECRET_2}",
		"API_KEY=«API_KEY» and $TMP_SECRET_1 and ${TMP_SECRET_2}",
		`KEY="sk-live-0123456789abcdef"`,
		`KEY='sk-live-0123456789abcdef'`,
		"KEY=sk-live-0123456789abcdef",
		"https://x.test/cb?token=" + jwt,
		"Authorization: Bearer abc123def456",
		"Authorization: Bearer token",
		"password=mysecret&username=bob",
		"a=1&token=abcdef123456\nb=2&password=hunter2hunter2",
		pem,
		"postgres://app:s3cretPassw0rd@db.internal:5432/app?sslmode=disable",
		"redis://:pw0rdvalue@cache:6379/0",
	}
}

type redactGoldenRow struct {
	Plain string `json:"plain"`
	Named string `json:"named"`
}

func TestRedactGolden(t *testing.T) {
	named := NewNamedRedactor(map[string]string{"API_KEY": "sk-live-0123456789abcdef"})
	got := map[string]redactGoldenRow{}
	for _, s := range redactCorpus() {
		got[s] = redactGoldenRow{Plain: (*Redactor)(nil).redact(s, true), Named: named.redact(s, true)}
	}
	if *updateRedactGolden {
		b, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(redactGoldenPath, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	b, err := os.ReadFile(redactGoldenPath)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]redactGoldenRow
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	if len(want) != len(got) {
		t.Fatalf("golden has %d rows, corpus has %d", len(want), len(got))
	}
	for s, g := range got {
		if w, ok := want[s]; !ok || w != g {
			t.Errorf("input %q\n got %+v\nwant %+v", s, g, w)
		}
	}
}

// redactParityExceptions lists the corpus strings that the parity test skips.
var redactParityExceptions = map[string]string{}

// TestRedactFindParity checks that Find and redact agree on the spans.
func TestRedactFindParity(t *testing.T) {
	for _, s := range redactCorpus() {
		if reason, ok := redactParityExceptions[s]; ok {
			t.Logf("skip %q: %s", s, reason)
			continue
		}
		var r *Redactor
		out := r.redact(s, true)
		spans := r.Find(s)
		if out != s && len(spans) == 0 {
			t.Errorf("redact changes %q to %q, Find reports no span", s, out)
			continue
		}
		cursor, last := 0, 0
		// The text outside the spans stays in order in the output. A quote next to a span may go.
		for _, m := range spans {
			if len(s[m.Start:m.End]) >= 8 && strings.Contains(out, s[m.Start:m.End]) {
				t.Errorf("redact keeps the span %q of %q: %q", s[m.Start:m.End], s, out)
			}
			start, end := m.Start, m.End
			if start > last && strings.ContainsRune(`'"`, rune(s[start-1])) {
				start--
			}
			if end < len(s) && strings.ContainsRune(`'"`, rune(s[end])) {
				end++
			}
			if start < last {
				start = last
			}
			seg := s[last:start]
			i := strings.Index(out[cursor:], seg)
			if i < 0 {
				t.Errorf("redact lost %q of %q: %q", seg, s, out)
				break
			}
			cursor += i + len(seg)
			last = end
		}
	}
}
