package secret

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/shell"
)

// gcOut is what gcloud secrets versions access --format=json prints.
func gcOut(secret string) string {
	return `{"name":"projects/1/secrets/db/versions/1","payload":{"data":"` + base64.URLEncoding.EncodeToString([]byte(secret)) + `","dataCrc32c":"1"}}`
}

// gcArgv is the whole command. --format=json[private] is exact: without
// private gcloud copies the secret into its own log file.
func gcArgv(version, secret, project string) []string {
	argv := []string{"gcloud", "secrets", "versions", "access", version, "--secret=" + secret}
	if project != "" {
		argv = append(argv, "--project="+project)
	}
	return append(argv, "--format=json[private]", "--quiet", "--verbosity=error", "--no-log-http", "--user-output-enabled")
}

func TestGCPSMRefs(t *testing.T) {
	for _, ref := range []string{
		"gcp-sm:", "gcp-sm:#k", "gcp-sm:db#", "gcp-sm:my db#k", "gcp-sm:db\n#k", "gcp-sm:db#a\tb",
		"gcp-sm:-db", "gcp-sm:db.x", "gcp-sm:db@1", "gcp-sm:db?version=1", "gcp-sm:file:///etc/passwd",
		"gcp-sm:db/versions/", "gcp-sm:db/versions/-1", "gcp-sm:db/versions/--flags-file=x", "gcp-sm:db/version/1",
		"gcp-sm:secrets/db", "gcp-sm:projects/p/secrets/", "gcp-sm:projects//secrets/db", "gcp-sm:projects/-p/secrets/db",
		"gcp-sm:projects/P/secrets/db", "gcp-sm:projects/p/topics/db", "gcp-sm:projects/p/secrets/db/versions/1/x",
		"gcp-sm://secretmanager.googleapis.com/projects/p/secrets/db", "gcp-sm:arn:aws:secretsmanager:eu-west-1:1:secret:db",
	} {
		fake := &shell.Fake{}
		_, err := (&Local{Exec: fake}).Resolve(t.Context(), ref)
		if !matches(err, "use gcp-sm:secret#key") {
			t.Errorf("Resolve(%q): err = %v", ref, err)
		}
		checkCalls(t, fake, nil)
	}
	for _, ref := range []string{"gcp-sm:projects/p/locations/europe-west1/secrets/db", "gcp-sm:projects/p/locations/l/secrets/db/versions/1#k"} {
		fake := &shell.Fake{}
		_, err := (&Local{Exec: fake}).Resolve(t.Context(), ref)
		if !matches(err, "regional secrets") {
			t.Errorf("Resolve(%q): err = %v", ref, err)
		}
		checkCalls(t, fake, nil)
	}
}

func TestGCPSM(t *testing.T) {
	argv := gcArgv("latest", "db", "")
	const odd = " p\"a'ss\\$`#\n é 🙂 \n"
	exit := func(stderr string) error { return &shell.ExitError{Code: 1, Stderr: []byte(stderr)} }
	gc := func(msg string) error { return exit("ERROR: (gcloud.secrets.versions.access) " + msg + "\n") }
	const login = "run gcloud auth login"
	const denied = "PERMISSION_DENIED: Permission 'secretmanager.versions.access' denied for resource 'projects/p/secrets/db/versions/latest' (or it may not exist)."
	tests := []struct {
		name    string
		ref     string
		out     string
		err     error
		argv    []string
		want    string
		wantErr string
		notErr  string
	}{
		{name: "the whole secret", ref: "gcp-sm:db", out: gcOut(odd), argv: argv, want: odd},
		{name: "bytes that aren't text", ref: "gcp-sm:db", out: gcOut("\xff\x00\xfe\n\n"), argv: argv, want: "\xff\x00\xfe\n\n"},
		{name: "the other base64 alphabet", ref: "gcp-sm:db", out: `{"payload":{"data":"+/8="}}`, argv: argv, want: "\xfb\xff"},
		{name: "a key", ref: "gcp-sm:db#password", out: gcOut(`{"password":"pa ss"}`), argv: argv, want: "pa ss"},
		{name: "hash in the key", ref: "gcp-sm:db#a#b", out: gcOut(`{"a#b":"x"}`), argv: argv, want: "x"},
		{name: "a number", ref: "gcp-sm:db#port", out: gcOut(`{"port":5432}`), argv: argv, want: "5432"},
		{name: "a version", ref: "gcp-sm:db/versions/3", out: gcOut("v"), argv: gcArgv("3", "db", ""), want: "v"},
		{name: "a version alias", ref: "gcp-sm:db/versions/prod-now#k", out: gcOut(`{"k":"v"}`), argv: gcArgv("prod-now", "db", ""), want: "v"},
		{name: "a named project", ref: "gcp-sm:projects/acme-ops/secrets/db", out: gcOut("v"), argv: gcArgv("latest", "db", "acme-ops"), want: "v"},
		{name: "a domain project and a version", ref: "gcp-sm:projects/example.com:ops/secrets/db/versions/2", out: gcOut("v"), argv: gcArgv("2", "db", "example.com:ops"), want: "v"},
		{name: "a secret named versions", ref: "gcp-sm:versions", out: gcOut("v"), argv: gcArgv("latest", "versions", ""), want: "v"},

		{name: "empty", ref: "gcp-sm:db", out: `{"payload":{}}`, argv: argv, wantErr: "gcp-sm:db: the secret is empty"},
		{name: "missing key", ref: "gcp-sm:db#nope", out: gcOut(`{"password":"s3cr3t"}`), argv: argv, wantErr: `the secret has no field "nope"`},
		{name: "an object", ref: "gcp-sm:db#c", out: gcOut(`{"c":{"p":"s3cr3t"}}`), argv: argv, wantErr: "isn't a string or a number"},
		{name: "not JSON", ref: "gcp-sm:db#k", out: gcOut("s3cr3t"), argv: argv, wantErr: "isn't a JSON object"},
		{name: "JSON null", ref: "gcp-sm:db#k", out: gcOut("null"), argv: argv, wantErr: "isn't a JSON object"},
		{name: "JSON with bytes that aren't text", ref: "gcp-sm:db#k", out: gcOut("{\"k\":\"s3cr3t\xff\"}"), argv: argv, wantErr: "isn't a JSON object"},
		{name: "no payload", ref: "gcp-sm:db", out: `{"name":"x","warn":"s3cr3t"}`, argv: argv, wantErr: "can't read the output of gcloud"},
		{name: "output that is not JSON", ref: "gcp-sm:db", out: "s3cr3t", argv: argv, wantErr: "can't read the output of gcloud"},
		{name: "data that is not base64", ref: "gcp-sm:db", out: `{"payload":{"data":"s3cr3t!"}}`, argv: argv, wantErr: "can't read the output of gcloud"},

		{name: "no CLI", ref: "gcp-sm:db", argv: argv, wantErr: "gcp-sm:db: the Google Cloud CLI (gcloud) is not installed",
			err: &exec.Error{Name: "gcloud", Err: exec.ErrNotFound}},
		{name: "no such secret", ref: "gcp-sm:db", argv: argv, wantErr: "no such version of it, or gcloud's project is not the one you mean",
			err: gc("NOT_FOUND: Secret [projects/1/secrets/db] not found or has no versions.")},
		{name: "no such secret, project named", ref: "gcp-sm:projects/p/secrets/db", argv: gcArgv("latest", "db", "p"), wantErr: "has no such secret, or no such version of it",
			notErr: "project is not the one you mean",
			err:    gc("NOT_FOUND: Secret [projects/p/secrets/db] not found.")},
		{name: "a warning first", ref: "gcp-sm:db", argv: argv, wantErr: "has no such secret",
			err: exit("WARNING: something else\nERROR: (gcloud.secrets.versions.access) NOT_FOUND: gone\n")},
		{name: "denied", ref: "gcp-sm:db", argv: argv, wantErr: "roles/secretmanager.secretAccessor",
			err: gc(denied)},
		{name: "missing scopes", ref: "gcp-sm:db", argv: argv, wantErr: "insufficient authentication scopes", notErr: "secretAccessor",
			err: gc("PERMISSION_DENIED: Request had insufficient authentication scopes.")},
		{name: "another denial", ref: "gcp-sm:db", argv: argv, wantErr: "organization's policy", notErr: "secretAccessor",
			err: gc("PERMISSION_DENIED: Request is prohibited by organization's policy.")},
		{name: "API not enabled", ref: "gcp-sm:db", argv: argv, wantErr: "the Secret Manager API is not enabled",
			err: gc("PERMISSION_DENIED: Secret Manager API has not been used in project 1 before or it is disabled.")},
		{name: "impersonation", ref: "gcp-sm:db", argv: argv, wantErr: "refused gcloud's impersonation",
			err: gc("PERMISSION_DENIED: Failed to impersonate [a@p.iam.gserviceaccount.com]. Make sure the account can.")},
		{name: "impersonating no such account", ref: "gcp-sm:db", argv: argv, wantErr: "Not found; Gaia id", notErr: "serviceAccountTokenCreator",
			err: gc("NOT_FOUND: Failed to impersonate [a@p.iam.gserviceaccount.com]. Make sure. Not found; Gaia id not found")},
		{name: "impersonating with its API off", ref: "gcp-sm:db", argv: argv, wantErr: "IAM Service Account Credentials API", notErr: "serviceAccountTokenCreator",
			err: gc("PERMISSION_DENIED: Failed to impersonate [a@p.iam.gserviceaccount.com]. Make sure. IAM Service Account Credentials API has not been used in project 1 before.")},
		{name: "unauthenticated", ref: "gcp-sm:db", argv: argv, wantErr: login, err: gc("UNAUTHENTICATED: Request had invalid authentication credentials.")},
		{name: "disabled", ref: "gcp-sm:db", argv: argv, wantErr: "that version of the secret is disabled",
			err: gc("FAILED_PRECONDITION: Secret Version [projects/1/secrets/db/versions/1] is in DISABLED state.")},
		{name: "destroyed", ref: "gcp-sm:db", argv: argv, wantErr: "that version of the secret is destroyed",
			err: gc("FAILED_PRECONDITION: Secret Version [projects/1/secrets/db/versions/1] is in DESTROYED state.")},
		{name: "another precondition", ref: "gcp-sm:db", argv: argv, wantErr: "the key is not usable",
			err: gc("FAILED_PRECONDITION: the key is not usable")},
		{name: "another status", ref: "gcp-sm:db", argv: argv, wantErr: "INVALID_ARGUMENT: bad",
			err: gc("INVALID_ARGUMENT: bad")},
		{name: "no account", ref: "gcp-sm:db", argv: argv, wantErr: login,
			err: gc("You do not currently have an active account selected.\nPlease run:\n\n  $ gcloud auth login")},
		{name: "refresh", ref: "gcp-sm:db", argv: argv, wantErr: login,
			err: gc("There was a problem refreshing your current auth tokens: invalid_grant: Bad Request")},
		{name: "refresh of a named account", ref: "gcp-sm:db", argv: argv, wantErr: login,
			err: gc("There was a problem refreshing auth tokens for account you@example.com: invalid_grant: Bad Request")},
		{name: "refresh without a network", ref: "gcp-sm:db", argv: argv, wantErr: "Failed to resolve", notErr: login,
			err: gc("There was a problem refreshing your current auth tokens: HTTPSConnectionPool(host='oauth2.googleapis.com', port=443): Failed to resolve")},
		{name: "refresh blocked by context-aware access", ref: "gcp-sm:db", argv: argv, wantErr: "Account restricted", notErr: "doesn't accept your login",
			err: gc("There was a problem refreshing your current auth tokens: access_denied: Account restricted")},
		{name: "reauth", ref: "gcp-sm:db", argv: argv, wantErr: login,
			err: gc("There was a problem reauthenticating while refreshing your current auth tokens: x")},
		{name: "reauth without a terminal", ref: "gcp-sm:db", argv: argv, wantErr: login,
			err: gc("Reauthentication failed. cannot prompt during non-interactive execution.")},
		{name: "no valid credentials", ref: "gcp-sm:db", argv: argv, wantErr: login,
			err: gc("Your current active account [you@example.com] does not have any valid credentials")},
		{name: "no project", ref: "gcp-sm:db", argv: argv, wantErr: "gcloud has no project set",
			err: gc("Error parsing [version].\nThe [version] resource is not properly specified.\nFailed to find attribute [project]. The attribute can be set in the following ways:")},

		// Names with a trap word in them change nothing: the status right
		// after the command says what went wrong.
		{name: "denied, a secret named NOT_FOUND", ref: "gcp-sm:NOT_FOUND-UNAUTHENTICATED", argv: gcArgv("latest", "NOT_FOUND-UNAUTHENTICATED", ""), wantErr: "denied access",
			err: gc("PERMISSION_DENIED: Permission 'secretmanager.versions.access' denied for resource 'projects/p/secrets/NOT_FOUND-UNAUTHENTICATED'")},
		{name: "not found, a secret named like other errors", ref: "gcp-sm:impersonate-DISABLED-PERMISSION_DENIED", argv: gcArgv("latest", "impersonate-DISABLED-PERMISSION_DENIED", ""), wantErr: "has no such secret",
			err: gc("NOT_FOUND: Secret [projects/p/secrets/impersonate-DISABLED-PERMISSION_DENIED] not found.")},
		{name: "a status that isn't right after the command", ref: "gcp-sm:db", argv: argv, wantErr: "something odd",
			err: gc("something odd: NOT_FOUND: x")},
		{name: "an error that isn't the command's", ref: "gcp-sm:db", argv: argv, wantErr: "NOT_FOUND",
			err: exit("python: NOT_FOUND: x\n")},
		{name: "the command's error in the middle of a line", ref: "gcp-sm:db", argv: argv, wantErr: "WARNING: last time: ERROR:",
			err: exit("WARNING: last time: ERROR: (gcloud.secrets.versions.access) NOT_FOUND: x\n")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &shell.Fake{Func: func([]string) ([]byte, []byte, error) { return []byte(tt.out), nil, tt.err }}
			got, err := (&Local{Exec: fake}).Resolve(t.Context(), tt.ref)
			if got != tt.want || !matches(err, tt.wantErr) {
				t.Errorf("got %q, %v; want %q, %q", got, err, tt.want, tt.wantErr)
			}
			if err != nil && strings.Contains(err.Error(), "s3cr3t") {
				t.Errorf("the error shows the secret: %v", err)
			}
			if tt.notErr != "" && matches(err, tt.notErr) {
				t.Errorf("err = %v; it shouldn't say %q", err, tt.notErr)
			}
			checkCalls(t, fake, tt.argv)
		})
	}
}

// TestGCPSMFakeCLI runs a stand-in for gcloud found on PATH, as the real one
// is, and checks what it is given, that it gets no input, and that its
// failures keep the secret out of the error.
func TestGCPSMFakeCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script")
	}
	dir := t.TempDir()
	script := `#!/bin/sh
printf '%s\n' "$@" > "$FAKE_GCLOUD_ARGS"
if read -r line; then echo "got input" >&2; exit 2; fi
case "$5" in
  --secret=db) printf '%s' "$FAKE_GCLOUD_JSON" ;;
  --secret=denied) echo "ERROR: (gcloud.secrets.versions.access) PERMISSION_DENIED: Permission 'secretmanager.versions.access' denied" >&2; echo "s3cret-stdout"; exit 1 ;;
  *) echo "ERROR: (gcloud.secrets.versions.access) NOT_FOUND: no" >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "gcloud"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	args := filepath.Join(dir, "args")
	t.Setenv("FAKE_GCLOUD_ARGS", args)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	l := &Local{}
	ctx := t.Context()

	for _, value := range []string{"plain", " lead and trail ", "two\nlines\n", `q"u'o$te\` + "`", "ünï 🙂", "\x00\xff"} {
		t.Setenv("FAKE_GCLOUD_JSON", gcOut(value))
		if got, err := l.Resolve(ctx, "gcp-sm:db"); err != nil || got != value {
			t.Errorf("%q: got %q, %v", value, got, err)
		}
	}
	got, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	if want := gcArgv("latest", "db", "")[1:]; !slices.Equal(strings.Split(strings.TrimSuffix(string(got), "\n"), "\n"), want) {
		t.Errorf("gcloud got %q, want %q", got, want)
	}

	t.Setenv("FAKE_GCLOUD_JSON", gcOut(`{"password":"s3cret-value"}`))
	for ref, want := range map[string]string{
		"gcp-sm:db#user":         `the secret has no field "user"`,
		"gcp-sm:other#password":  "has no such secret",
		"gcp-sm:denied#password": "denied access",
	} {
		got, err := l.Resolve(ctx, ref)
		if got != "" || !matches(err, want) {
			t.Errorf("%s: got %q, %v; want %q", ref, got, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: the error shows a secret: %v", ref, err)
		}
	}

	t.Setenv("PATH", t.TempDir())
	if _, err := l.Resolve(ctx, "gcp-sm:db"); !matches(err, "the Google Cloud CLI (gcloud) is not installed") {
		t.Errorf("no gcloud on PATH: err = %v", err)
	}
}
