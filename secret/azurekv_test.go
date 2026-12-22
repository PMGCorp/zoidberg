package secret

import (
	"context"
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/shell"
)

// azOut is what az keyvault secret show --output=json prints.
func azOut(t *testing.T, value string) string {
	t.Helper()
	out, err := json.Marshal(map[string]any{"value": value, "contentType": nil, "attributes": map[string]any{"enabled": true}})
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func azArgv(vault, name string, more ...string) []string {
	argv := []string{"az", "keyvault", "secret", "show", "--vault-name=" + vault, "--name=" + name}
	return append(append(argv, more...), "--output=json")
}

func TestAzureKVRefs(t *testing.T) {
	long := strings.Repeat("a", 25)
	for _, ref := range []string{
		"azure-kv:", "azure-kv:#k", "azure-kv:db", "azure-kv:vlt/db#", "azure-kv:vlt/", "azure-kv:/db",
		"azure-kv:ab/db", "azure-kv:" + long + "/db", "azure-kv:vlt/" + strings.Repeat("a", 128),
		"azure-kv:vlt/db.x", "azure-kv:vlt/db_x", "azure-kv:vlt/my db", "azure-kv:my vault/db", "azure-kv:vlt/@file",
		"azure-kv:@vault/db", "azure-kv:v=@x/db", "azure-kv:vlt.vault.azure.net/db", "azure-kv:vlt/db/",
		"azure-kv:vlt/db/1-2", "azure-kv:vlt/db/@f", "azure-kv:vlt/db/1/x", "azure-kv:vlt/db\n#k",
		"azure-kv:vlt/db#a\tb", "azure-kv:vlt/db#a\x00", "azure-kv://vlt/db", "azure-kv:http://vlt.vault.azure.net/secrets/db",
	} {
		fake := &shell.Fake{}
		_, err := (&Local{Exec: fake}).Resolve(t.Context(), ref)
		if !matches(err, "use azure-kv:vault/secret#key") {
			t.Errorf("Resolve(%q): err = %v", ref, err)
		}
		checkCalls(t, fake, nil)
	}
	for _, ref := range []string{"azure-kv:https://vlt.vault.azure.net/secrets/db", "azure-kv:https://evil.example/secrets/db/1#k"} {
		fake := &shell.Fake{}
		_, err := (&Local{Exec: fake}).Resolve(t.Context(), ref)
		if !matches(err, "as azure-kv:VAULT/NAME/VERSION") {
			t.Errorf("Resolve(%q): err = %v", ref, err)
		}
		checkCalls(t, fake, nil)
	}
}

func TestAzureKV(t *testing.T) {
	argv := azArgv("vlt", "db")
	const odd = " p\"a'ss\\$`#\n é 🙂 \u00a0\n"
	exit := func(stderr string) error { return &shell.ExitError{Code: 1, Stderr: []byte(stderr)} }
	az := func(msg string) error { return exit("ERROR: " + msg + "\n") }
	forbidden := func(message, inner string) error {
		return az("(Forbidden) " + message + "\nCode: Forbidden\nMessage: " + message +
			"\nInner error: {\n    \"code\": \"" + inner + "\"\n}")
	}
	const rbac = "Key Vault Secrets User"
	const noVault = "couldn't find the vault's address"
	tests := []struct {
		name    string
		ref     string
		out     string
		stderr  string
		err     error
		argv    []string
		want    string
		wantErr string
		notErr  string
	}{
		{name: "the whole secret", ref: "azure-kv:vlt/db", out: azOut(t, odd), argv: argv, want: odd},
		{name: "a key", ref: "azure-kv:vlt/db#password", out: azOut(t, `{"password":"pa ss"}`), argv: argv, want: "pa ss"},
		{name: "hash and space in the key", ref: "azure-kv:vlt/db#a# b", out: azOut(t, `{"a# b":"x"}`), argv: argv, want: "x"},
		{name: "a number", ref: "azure-kv:vlt/db#port", out: azOut(t, `{"port":5432}`), argv: argv, want: "5432"},
		{name: "a version", ref: "azure-kv:vlt/db/0a1B", out: azOut(t, "v"), argv: azArgv("vlt", "db", "--version=0a1B"), want: "v"},
		{name: "expired", ref: "azure-kv:vlt/db", out: `{"value":"old","attributes":{"expires":"2000-01-01T00:00:00+00:00","notBefore":"2999-01-01T00:00:00+00:00"}}`, argv: argv, want: "old"},
		{name: "a warning on success", ref: "azure-kv:vlt/db", out: azOut(t, "v"), stderr: "WARNING: something else\n", argv: argv, want: "v"},

		{name: "empty", ref: "azure-kv:vlt/db", out: azOut(t, ""), argv: argv, wantErr: "azure-kv:vlt/db: the secret is empty"},
		{name: "missing key", ref: "azure-kv:vlt/db#nope", out: azOut(t, `{"password":"s3cr3t"}`), argv: argv, wantErr: `the secret has no field "nope"`},
		{name: "not JSON", ref: "azure-kv:vlt/db#k", out: azOut(t, "s3cr3t"), argv: argv, wantErr: "isn't a JSON object"},
		{name: "no value", ref: "azure-kv:vlt/db", out: `{"id":"s3cr3t"}`, argv: argv, wantErr: "can't read the output of az"},
		{name: "not JSON output", ref: "azure-kv:vlt/db", out: "s3cr3t", argv: argv, wantErr: "can't read the output of az"},
		{name: "Latin-1 output", ref: "azure-kv:vlt/db", out: "{\"value\":\"s3cr3t\xe9\"}", argv: argv, wantErr: "as UTF-8"},
		{name: "characters left out", ref: "azure-kv:vlt/db", out: azOut(t, "s3cr3t"), argv: argv, wantErr: "as UTF-8",
			stderr: "WARNING: Unable to encode the output with cp1252 encoding. Unsupported characters are discarded.\n"},

		{name: "no CLI", ref: "azure-kv:vlt/db", argv: argv, wantErr: "azure-kv:vlt/db: the Azure CLI (az) is not installed",
			err: &exec.Error{Name: "az", Err: exec.ErrNotFound}},
		{name: "not logged in", ref: "azure-kv:vlt/db", argv: argv, wantErr: "az is not logged in: run az login",
			err: az("Please run 'az login' to setup account.")},
		{name: "a warning first, CRLF", ref: "azure-kv:vlt/db", argv: argv, wantErr: "has no such secret",
			err: exit("WARNING: something\r\nERROR: (SecretNotFound) gone\r\n")},
		{name: "an inner code, CRLF", ref: "azure-kv:vlt/db", argv: argv, wantErr: rbac,
			err: exit("ERROR: (Forbidden) no\r\nCode: Forbidden\r\nInner error: {\r\n    \"code\": \"ForbiddenByRbac\"\r\n}\r\n")},
		{name: "expired login is az's words", ref: "azure-kv:vlt/db", argv: argv, wantErr: "AADSTS700082",
			err: az("AADSTS700082: The refresh token has expired.\nRun the command below to authenticate interactively:\naz login")},
		{name: "no such secret", ref: "azure-kv:vlt/db", argv: argv, wantErr: "no such secret, or no such version",
			err: az("(SecretNotFound) A secret with (name/id) db was not found in this key vault.")},
		{name: "rbac", ref: "azure-kv:vlt/db", argv: argv, wantErr: rbac, err: forbidden("Caller is not authorized.", "ForbiddenByRbac")},
		{name: "access policy", ref: "azure-kv:vlt/db", argv: argv, wantErr: "secret permission get", notErr: rbac,
			err: forbidden("The user does not have secrets get permission.", "AccessDenied")},
		{name: "firewall", ref: "azure-kv:vlt/db", argv: argv, wantErr: "firewall", notErr: rbac, err: forbidden("Client address is not authorized.", "ForbiddenByFirewall")},
		{name: "private only", ref: "azure-kv:vlt/db", argv: argv, wantErr: "private endpoint", notErr: rbac, err: forbidden("Public network access is disabled.", "ForbiddenByConnection")},
		{name: "disabled", ref: "azure-kv:vlt/db", argv: argv, wantErr: "is disabled", notErr: rbac, err: forbidden("Operation get is not allowed on a disabled secret.", "SecretDisabled")},
		{name: "forbidden for another cause", ref: "azure-kv:vlt/db", argv: argv, wantErr: "something new", notErr: "denied access",
			err: forbidden("something new", "ForbiddenBySomethingElse")},
		{name: "forbidden without an inner code", ref: "azure-kv:vlt/db", argv: argv, wantErr: "ForbiddenByRbac was said", notErr: rbac,
			err: az("(Forbidden) ForbiddenByRbac was said")},
		{name: "unreadable inner code", ref: "azure-kv:vlt/db", argv: argv, wantErr: "Inner error: {oops", notErr: "denied",
			err: az("(Forbidden) no\nInner error: {oops")},
		{name: "an inner code under another code", ref: "azure-kv:vlt/db", argv: argv, wantErr: "(Unauthorized)", notErr: rbac,
			err: az("(Unauthorized) no\nInner error: {\n    \"code\": \"ForbiddenByRbac\"\n}")},
		{name: "no such vault", ref: "azure-kv:My-Vault/db", argv: azArgv("My-Vault", "db"), wantErr: noVault,
			err: az("HTTPSConnection(host='my-vault.vault.azure.net', port=443): Failed to resolve 'my-vault.vault.azure.net' ([Errno 8] nodename nor servname provided, or not known)")},
		{name: "the login's host doesn't resolve", ref: "azure-kv:login/db", argv: azArgv("login", "db"), wantErr: "login.microsoftonline.com", notErr: noVault,
			err: az("HTTPSConnectionPool(host='login.microsoftonline.com', port=443): Failed to resolve 'login.microsoftonline.com'")},
		{name: "connection refused", ref: "azure-kv:vlt/db", argv: argv, wantErr: "Connection refused", notErr: noVault,
			err: az("HTTPSConnection(host='vlt.vault.azure.net', port=443): Failed to establish a new connection: [Errno 61] Connection refused")},

		// Names with a trap word in them change nothing.
		{name: "denied, trap names", ref: "azure-kv:SecretNotFound/AccessDenied", argv: azArgv("SecretNotFound", "AccessDenied"), wantErr: rbac,
			err: forbidden("Caller can't read vault SecretNotFound secret AccessDenied ForbiddenByFirewall", "ForbiddenByRbac")},
		{name: "not found, trap names", ref: "azure-kv:Forbidden/SecretDisabled", argv: azArgv("Forbidden", "SecretDisabled"), wantErr: "no such secret",
			err: az("(SecretNotFound) A secret with (name/id) SecretDisabled was not found in Forbidden.")},
		{name: "an error that isn't at a line's start", ref: "azure-kv:vlt/db", argv: argv, wantErr: "WARNING: last time", notErr: "no such secret",
			err: exit("WARNING: last time: ERROR: (SecretNotFound) x\n")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &shell.Fake{Func: func([]string) ([]byte, []byte, error) { return []byte(tt.out), []byte(tt.stderr), tt.err }}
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

// The names are exact: az reads no others, and one that is wrong is silently
// ignored.
func TestAzureKVEnvironment(t *testing.T) {
	t.Setenv("AZURE_KV_TEST_MARK", "kept")
	t.Setenv("LC_ALL", "en_US.ISO8859-1")
	fake := &shell.Fake{Func: func([]string) ([]byte, []byte, error) { return []byte(azOut(t, "v")), nil, nil }}
	if _, err := (&Local{Exec: fake}).Resolve(t.Context(), "azure-kv:vlt/db"); err != nil {
		t.Fatal(err)
	}
	env := fake.Envs()[0]
	want := []string{
		"AZURE_LOGGING_ENABLE_LOG_FILE=false", "AZURE_AUTO-UPGRADE_ENABLE=false",
		"AZURE_EXTENSION_USE_DYNAMIC_INSTALL=no", "AZURE_CORE_ONLY_SHOW_ERRORS=false", "LC_ALL=C",
	}
	// Last, so they win over the tool's own.
	if len(env) < len(want) || !slices.Equal(env[len(env)-len(want):], want) || !slices.Contains(env, "AZURE_KV_TEST_MARK=kept") {
		t.Errorf("az's environment ends %q", env[max(0, len(env)-len(want)-1):])
	}
}

type plainExec struct{ ran bool }

func (p *plainExec) Run(context.Context, string, ...string) ([]byte, []byte, error) {
	p.ran = true
	return nil, nil, nil
}

func TestAzureKVNeedsEnvRunner(t *testing.T) {
	executor := &plainExec{}
	_, err := (&Local{Exec: executor}).Resolve(t.Context(), "azure-kv:vlt/db")
	if !matches(err, "can't set a command's environment") || executor.ran {
		t.Errorf("ran = %v, err = %v", executor.ran, err)
	}
}

// TestAzureKVFakeCLI runs a stand-in for az found on PATH, as the real one
// is: what it is given, that it gets no input, and that a failure keeps the
// secret out of the error.
func TestAzureKVFakeCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script")
	}
	dir := t.TempDir()
	// bash keeps a variable with a hyphen in its name; sh may not.
	script := `#!/bin/bash
if read -r line; then echo "got input" >&2; exit 2; fi
if [ "$(printenv AZURE_AUTO-UPGRADE_ENABLE)" != false ] || [ "$LC_ALL" != C ]; then echo "environment" >&2; exit 2; fi
case "$5" in
  --name=db) printf '{"value":"two\\nlines\\n"}' ;;
  --name=denied) echo "ERROR: (Forbidden) no" >&2; echo "s3cr3t-stdout"; exit 1 ;;
  *) printf 'ERROR: (SecretNotFound) no\n' >&2; exit 3 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "az"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	l := &Local{}
	if got, err := l.Resolve(t.Context(), "azure-kv:vlt/db"); err != nil || got != "two\nlines\n" {
		t.Errorf("got %q, %v", got, err)
	}
	for ref, want := range map[string]string{"azure-kv:vlt/denied": "(Forbidden) no", "azure-kv:vlt/other": "no such secret"} {
		got, err := l.Resolve(t.Context(), ref)
		if got != "" || !matches(err, want) {
			t.Errorf("%s: got %q, %v; want %q", ref, got, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "s3cr3t") {
			t.Errorf("%s: the error shows the output: %v", ref, err)
		}
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := l.Resolve(t.Context(), "azure-kv:vlt/db"); !matches(err, "the Azure CLI (az) is not installed") {
		t.Errorf("no az on PATH: err = %v", err)
	}
}
