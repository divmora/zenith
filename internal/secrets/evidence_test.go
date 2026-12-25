package secrets

import (
	"strings"
	"testing"
)

func TestMaskLines(t *testing.T) {
	cases := []struct{ path, in, want string }{
		{"a.go", `password := "hunter2"`, `password := "[REDACTED]"`},
		{"a.go", `if dbPassword == "hunter2" {`, `if dbPassword == "[REDACTED]" {`},
		{"a.ts", `const apiKey: string = 'k1-abc';`, `const apiKey: string = '[REDACTED]';`},
		{"a.php", `'token' => 'abc', 'password' => 'def'`, `'token' => '[REDACTED]', 'password' => '[REDACTED]'`},
		{"a.go", `const password = "password"`, `const password = "[REDACTED]"`},
		{"a.go", `dsn := "postgres://app:s3cret@db/app"`, `dsn := "postgres://app:[REDACTED]@db/app"`},
		{".env", `DB_PASSWORD=hunter2`, `DB_PASSWORD=[REDACTED]`},
		{"app.yml", `  password: hunter2 # local`, `  password: [REDACTED] # local`},
		{"app.yml", `  password: ${DB_PASSWORD}`, `  password: ${DB_PASSWORD}`},
		{"a.go", `password := cfg.Password`, `password := cfg.Password`},
		{"a.go", `token := r.Header.Get("X-Token")`, `token := r.Header.Get("X-Token")`},
		{"a.go", `if token == "" {`, `if token == "" {`},
	}
	for _, c := range cases {
		if got := strings.Join(MaskLines(c.path, c.in), "\n"); got != c.want {
			t.Errorf("%s: %s\n got %s\nwant %s", c.path, c.in, got, c.want)
		}
	}
}

func TestMaskAll(t *testing.T) {
	for in, want := range map[string]string{
		`	return connect("root", "hunter2")`: `	return connect("[REDACTED]", "[REDACTED]")`,
		`pin = 1234`:                         `pin = [REDACTED]`,
		`9f8e7d6c5b4a`:                       `[REDACTED]`,
		`func connect() *DB {`:               `func connect() *DB {`,
	} {
		if got := MaskAll(in); got != want {
			t.Errorf("MaskAll(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPrivateKeyBody(t *testing.T) {
	const l1, l2 = "MIIEvQIBADANBgkqhkiG9w0BAQEFAASC", "BKcwggSjAgEAAoIBAQC7VJTUt9Us8cKj"
	begin, end := "-----BEGIN PRIVATE KEY-----", "-----END PRIVATE KEY-----"
	for name, in := range map[string]string{
		"file":       begin + "\n" + l1 + "\n" + l2 + "\nabc=\n" + end + "\n",
		"read_file":  "     1\t" + begin + "\n     2\t" + l1 + "\n     3\t" + l2 + "\n     4\t" + end,
		"one line":   `key = "` + begin + `\n` + l1 + `\n` + l2 + `\n` + end + `"`,
		"with attrs": "-----BEGIN RSA PRIVATE KEY-----\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,AB\n\n" + l1 + "\n" + l2 + "\n" + end,
	} {
		got := NewRedactor().Redact(in)
		if strings.Contains(got, l1) || strings.Contains(got, l2) {
			t.Errorf("%s: the key is still there:\n%s", name, got)
		}
		if strings.Count(got, "\n") != strings.Count(in, "\n") {
			t.Errorf("%s: the number of lines changed", name)
		}
	}
	// Code that only mentions the header hides nothing else.
	code := "if strings.Contains(s, \"" + begin + "\") {\nreturnSomethingVeryLong\n}"
	if got := NewRedactor().Redact(code); !strings.Contains(got, "returnSomethingVeryLong") {
		t.Errorf("redacted code after a header: %s", got)
	}
}
