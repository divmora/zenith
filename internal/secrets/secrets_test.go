package secrets

import (
	"strings"
	"testing"
)

const awsKey = "AKIAABCDEFGHIJKLMNOP"

func TestFind(t *testing.T) {
	cases := map[string]bool{
		"key = " + awsKey:                                      true,
		`$apiToken = 'r9Fq2LmZx81KpQwe7Tn4';`:                  true,
		`'password' => 'S3cr3tValueThatIsLong',`:               true,
		"AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMIK7MDENGbPxRfiCYzz": true,
		`password: ${DB_PASSWORD}`:                             false,
		`token = config('services.api.token')`:                 false,
		`api_key = "your-api-key-here-please"`:                 false,
		`fmt.Println("hello")`:                                 false,
	}
	for in, want := range cases {
		if got := len(Find(in)) > 0; got != want {
			t.Errorf("Find(%q) = %v, want %v", in, Find(in), want)
		}
	}
}

func TestRedactorLearnsValues(t *testing.T) {
	r := NewRedactor()
	// A token read from a file...
	out := r.Redact("public const TOKEN = 'r9Fq2LmZx81KpQwe7Tn4';")
	if strings.Contains(out, "r9Fq2LmZx81KpQwe7Tn4") || !strings.Contains(out, Redacted) {
		t.Fatalf("not redacted: %s", out)
	}
	// ...is hidden later in a command that has no secret-looking name.
	cmd := `sed -i "s/r9Fq2LmZx81KpQwe7Tn4/config('api.token')/g" app/Cmd.php`
	if got := r.Redact(cmd); strings.Contains(got, "r9Fq2LmZx81KpQwe7Tn4") {
		t.Errorf("known value not redacted: %s", got)
	}
	if got := r.Redact("nothing here"); got != "nothing here" {
		t.Errorf("changed clean text: %s", got)
	}
	var nilR *Redactor
	if nilR.Redact("x "+awsKey) != "x "+awsKey {
		t.Error("nil redactor changed text")
	}
}

func TestScanDiff(t *testing.T) {
	diff := `diff --git a/debug-env.txt b/debug-env.txt
new file mode 100644
--- /dev/null
+++ b/debug-env.txt
@@ -0,0 +1,3 @@
+HOME=/home/zenith
+AWS_ACCESS_KEY_ID=` + awsKey + `
+fine line
diff --git a/a.go b/a.go
--- a/a.go
+++ b/a.go
@@ -10,2 +10,2 @@ func x() {
-	token := "r9Fq2LmZx81KpQwe7Tn4"
+	token := os.Getenv("TOKEN")
+	k := "` + awsKey + `" // zenith:allow
`
	got := ScanDiff(diff)
	if len(got) != 1 || got[0].Path != "debug-env.txt" || got[0].Line != 2 || got[0].Rule != "AWS access key ID" {
		t.Errorf("findings = %+v", got)
	}
}
