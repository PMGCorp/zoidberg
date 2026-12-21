package secret

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/PMGCorp/zoidberg/shell"
)

const awsARN = "arn:aws:secretsmanager:eu-west-1:123456789012:secret:prod/db-AbCdEf"

// smOut is what aws secretsmanager get-secret-value --output json prints.
func smOut(t *testing.T, fields map[string]any) string {
	t.Helper()
	b, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func smString(t *testing.T, secret string) string {
	t.Helper()
	return smOut(t, map[string]any{"ARN": awsARN, "Name": "prod/db", "VersionId": "v1", "SecretString": secret})
}

func TestAWSSMRefs(t *testing.T) {
	for _, ref := range []string{
		"aws-sm:", "aws-sm:#key", "aws-sm:prod/db#", "aws-sm:prod db#k", "aws-sm:prod/db\n#k", "aws-sm:prod/db:x#k",
		"aws-sm:file:///etc/passwd#k", "aws-sm:https://example.com/x#k", "aws-sm:arn:aws:s3:::bucket#k",
		"aws-sm:arn:aws:secretsmanager:eu-west-1:123456789012:parameter:x#k", "aws-sm:arn:aws:secretsmanager::123:secret:x#k",
		"aws-sm:prod/db?#k", "aws-sm:prod/db?version-stage=#k", "aws-sm:prod/db?version-stage=A&version-id=B#k",
		"aws-sm:prod/db?region=us-east-1#k", "aws-sm:prod/db?version-id=file://x#k", "aws-sm:prod/db?version-id=a b#k",
		"aws-sm:arn:aws:ssm:eu-west-1:123456789012:secret:x#k", "aws-sm:prod/db#a\tb",
	} {
		fake := &shell.Fake{}
		_, err := (&Local{Exec: fake}).Resolve(t.Context(), ref)
		if !matches(err, "aws-sm:") {
			t.Errorf("Resolve(%q): err = %v", ref, err)
		}
		checkCalls(t, fake, nil)
	}
}

func TestAWSSM(t *testing.T) {
	name := []string{"aws", "secretsmanager", "get-secret-value", "--secret-id=prod/db", "--output=json"}
	arn := []string{"aws", "secretsmanager", "get-secret-value", "--secret-id=" + awsARN, "--region=eu-west-1", "--output=json"}
	const odd = " p\"a'ss\\$`#\n é 🙂 \n"
	exit := func(stderr string) error { return &shell.ExitError{Code: 254, Stderr: []byte(stderr)} }
	tests := []struct {
		name    string
		ref     string
		out     string
		err     error
		argv    []string
		want    string
		wantErr string
	}{
		{name: "a key", ref: "aws-sm:prod/db#password", out: smString(t, `{"password":"pa ss","user":"u"}`), argv: name, want: "pa ss"},
		{name: "the whole secret", ref: "aws-sm:prod/db", out: smString(t, odd), argv: name, want: odd},
		{name: "the whole secret, JSON", ref: "aws-sm:prod/db", out: smString(t, `{"a":1}`), argv: name, want: `{"a":1}`},
		{name: "odd characters in a key", ref: "aws-sm:prod/db#api key", out: smString(t, smOut(t, map[string]any{"api key": odd})), argv: name, want: odd},
		{name: "hash in the key", ref: "aws-sm:prod/db#a#b", out: smString(t, `{"a#b":"x"}`), argv: name, want: "x"},
		{name: "a number", ref: "aws-sm:prod/db#port", out: smString(t, `{"port":5432}`), argv: name, want: "5432"},
		{name: "an ARN names its region", ref: "aws-sm:" + awsARN + "#password", out: smString(t, `{"password":"p"}`), argv: arn, want: "p"},
		{name: "a version stage", ref: "aws-sm:prod/db?version-stage=AWSPREVIOUS#k", out: smString(t, `{"k":"old"}`),
			argv: []string{"aws", "secretsmanager", "get-secret-value", "--secret-id=prod/db", "--version-stage=AWSPREVIOUS", "--output=json"}, want: "old"},
		{name: "a version id", ref: "aws-sm:prod/db?version-id=ab12-cd#k", out: smString(t, `{"k":"v"}`),
			argv: []string{"aws", "secretsmanager", "get-secret-value", "--secret-id=prod/db", "--version-id=ab12-cd", "--output=json"}, want: "v"},
		{name: "a name that starts with a dash is a value", ref: "aws-sm:-x#k", out: smString(t, `{"k":"v"}`),
			argv: []string{"aws", "secretsmanager", "get-secret-value", "--secret-id=-x", "--output=json"}, want: "v"},
		{name: "empty", ref: "aws-sm:prod/db", out: smString(t, ""), argv: name, wantErr: "aws-sm:prod/db: the secret is empty"},
		{name: "missing key", ref: "aws-sm:prod/db#nope", out: smString(t, `{"password":"s3cr3t"}`), argv: name, wantErr: `the secret has no field "nope"`},
		{name: "an object", ref: "aws-sm:prod/db#conn", out: smString(t, `{"conn":{"p":"s3cr3t"}}`), argv: name, wantErr: `the field "conn" isn't a string or a number`},
		{name: "a list", ref: "aws-sm:prod/db#l", out: smString(t, `{"l":["s3cr3t"]}`), argv: name, wantErr: "isn't a string or a number"},
		{name: "null", ref: "aws-sm:prod/db#n", out: smString(t, `{"n":null}`), argv: name, wantErr: "isn't a string or a number"},
		{name: "not JSON", ref: "aws-sm:prod/db#k", out: smString(t, "s3cr3t"), argv: name, wantErr: "isn't a JSON object, so use the reference without #key"},
		{name: "a JSON list", ref: "aws-sm:prod/db#k", out: smString(t, `["s3cr3t"]`), argv: name, wantErr: "isn't a JSON object"},
		{name: "JSON null", ref: "aws-sm:prod/db#k", out: smString(t, `null`), argv: name, wantErr: "isn't a JSON object"},
		{name: "binary", ref: "aws-sm:prod/db", out: smOut(t, map[string]any{"Name": "prod/db", "SecretBinary": "czNjcjN0"}), argv: name, wantErr: "the secret is binary"},
		{name: "binary with a key", ref: "aws-sm:prod/db#k", out: smOut(t, map[string]any{"SecretBinary": "czNjcjN0"}), argv: name, wantErr: "the secret is binary"},
		{name: "no value in the output", ref: "aws-sm:prod/db", out: `{"Name":"prod/db","warn":"s3cr3t"}`, argv: name, wantErr: "can't read the output of aws secretsmanager"},
		{name: "output that is not JSON", ref: "aws-sm:prod/db", out: "s3cr3t", argv: name, wantErr: "can't read the output of aws secretsmanager"},
		{name: "no CLI", ref: "aws-sm:prod/db", argv: name, wantErr: "aws-sm:prod/db: the AWS CLI (aws) is not installed",
			err: &exec.Error{Name: "aws", Err: exec.ErrNotFound}},
		{name: "no credentials", ref: "aws-sm:prod/db", argv: name, wantErr: "AWS doesn't accept your login",
			err: exit("\nUnable to locate credentials. You can configure credentials by running \"aws configure\".\n")},
		{name: "expired token", ref: "aws-sm:prod/db", argv: name, wantErr: "run aws sso login",
			err: exit("An error occurred (ExpiredTokenException) when calling the GetSecretValue operation: The security token included in the request is expired\n")},
		{name: "expired SSO", ref: "aws-sm:prod/db", argv: name, wantErr: "AWS doesn't accept your login",
			err: exit("Error loading SSO Token: Token for https://x.awsapps.com/start does not exist\n")},
		{name: "expired token, the CLI's words", ref: "aws-sm:prod/db", argv: name, wantErr: "run aws sso login",
			err: exit("Token has expired and refresh failed\n")},
		{name: "expired SSO session", ref: "aws-sm:prod/db", argv: name, wantErr: "AWS doesn't accept your login",
			err: exit("The SSO session associated with this profile has expired or is otherwise invalid.\n")},
		{name: "unknown access key", ref: "aws-sm:prod/db", argv: name, wantErr: "AWS doesn't accept your login",
			err: exit("An error occurred (InvalidClientTokenId) when calling the GetSecretValue operation: The security token included in the request is invalid.\n")},
		{name: "wrong key", ref: "aws-sm:prod/db", argv: name, wantErr: "AWS doesn't accept your login",
			err: exit("An error occurred (UnrecognizedClientException) when calling the GetSecretValue operation: The security token included in the request is invalid.\n")},
		{name: "no region", ref: "aws-sm:prod/db", argv: name, wantErr: "no AWS region: set AWS_REGION",
			err: exit("\nYou must specify a region. You can also configure your region by running \"aws configure\".\n")},
		{name: "no such secret", ref: "aws-sm:prod/db", argv: name, wantErr: "AWS has no such secret, or no such version of it, or it is in another region",
			err: exit("An error occurred (ResourceNotFoundException) when calling the GetSecretValue operation: Secrets Manager can't find the specified secret.\n")},
		{name: "no such secret by ARN", ref: "aws-sm:" + awsARN + "#k", argv: arn, wantErr: "AWS has no such secret, or no such version of it",
			err: exit("An error occurred (ResourceNotFoundException) when calling the GetSecretValue operation: Secrets Manager can't find the specified secret.\n")},
		{name: "deleted", ref: "aws-sm:prod/db", argv: name, wantErr: "scheduled for deletion",
			err: exit("An error occurred (InvalidRequestException) when calling the GetSecretValue operation: You can't perform this operation on the secret because it was marked for deletion.\n")},
		{name: "another invalid request", ref: "aws-sm:prod/db", argv: name, wantErr: "invalid value for a parameter",
			err: exit("An error occurred (InvalidRequestException) when calling the GetSecretValue operation: invalid value for a parameter\n")},
		{name: "denied", ref: "aws-sm:prod/db", argv: name, wantErr: "AWS denied access",
			err: exit("An error occurred (AccessDeniedException) when calling the GetSecretValue operation: User: arn:aws:iam::123456789012:user/you is not authorized to perform: secretsmanager:GetSecretValue\n")},
		{name: "denied, for a secret with a word in its name", ref: "aws-sm:prod/expired-certs", argv: []string{"aws", "secretsmanager", "get-secret-value", "--secret-id=prod/expired-certs", "--output=json"}, wantErr: "AWS denied access",
			err: exit("An error occurred (AccessDeniedException) when calling the GetSecretValue operation: User: arn:aws:iam::123456789012:user/you is not authorized to perform: secretsmanager:GetSecretValue on resource: prod/expired-certs because no identity-based policy allows it\n")},
		{name: "denied, for a secret named sso-session", ref: "aws-sm:sso-session/x", argv: []string{"aws", "secretsmanager", "get-secret-value", "--secret-id=sso-session/x", "--output=json"}, wantErr: "AWS denied access",
			err: exit("An error occurred (AccessDeniedException) when calling the GetSecretValue operation: not authorized to perform: secretsmanager:GetSecretValue on resource: sso-session/x\n")},
		{name: "not found, for a secret named like another error", ref: "aws-sm:prod/accessdenied-marked-for-deletion", argv: []string{"aws", "secretsmanager", "get-secret-value", "--secret-id=prod/accessdenied-marked-for-deletion", "--output=json"}, wantErr: "AWS has no such secret",
			err: exit("An error occurred (ResourceNotFoundException) when calling the GetSecretValue operation: can't find prod/accessdenied-marked-for-deletion, expired, must specify a region\n")},
		{name: "denied, for a secret named like a login error", ref: "aws-sm:prod/unable-to-locate-credentials", argv: []string{"aws", "secretsmanager", "get-secret-value", "--secret-id=prod/unable-to-locate-credentials", "--output=json"}, wantErr: "AWS denied access",
			err: exit("An error occurred (AccessDeniedException) when calling the GetSecretValue operation: not authorized on resource: prod/unable-to-locate-credentials\n")},
		{name: "other failure", ref: "aws-sm:prod/db", argv: name, wantErr: "Could not connect to the endpoint URL",
			err: exit("Could not connect to the endpoint URL: \"https://secretsmanager.eu-west-1.amazonaws.com/\"")},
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
			checkCalls(t, fake, tt.argv)
		})
	}
}

// TestAWSSMFakeCLI runs a stand-in for the aws CLI found on PATH, as the real
// one is, and checks what it is given and that its failures keep the secret
// out of the error.
func TestAWSSMFakeCLI(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script")
	}
	dir := t.TempDir()
	script := `#!/bin/sh
# argv: secretsmanager get-secret-value --secret-id=ID --output=json
[ "$1 $2" = "secretsmanager get-secret-value" ] || { echo "unexpected: $*" >&2; exit 252; }
[ "$4" = "--output=json" ] || { echo "unexpected: $*" >&2; exit 252; }
case "$3" in
  --secret-id=prod/db) printf '%s' "$FAKE_AWS_JSON" ;;
  --secret-id=denied) echo "An error occurred (AccessDeniedException) when calling the GetSecretValue operation: no" >&2; echo "s3cret-stdout"; exit 254 ;;
  *) echo "An error occurred (ResourceNotFoundException) when calling the GetSecretValue operation: Secrets Manager can't find the specified secret." >&2; exit 254 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "aws"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	l := &Local{}
	ctx := t.Context()

	for _, value := range []string{"plain", " lead and trail ", "two\nlines\n", `q"u'o$te\` + "`", "ünï 🙂"} {
		t.Setenv("FAKE_AWS_JSON", smString(t, smOut(t, map[string]any{"password": value})))
		if got, err := l.Resolve(ctx, "aws-sm:prod/db#password"); err != nil || got != value {
			t.Errorf("%q: got %q, %v", value, got, err)
		}
		t.Setenv("FAKE_AWS_JSON", smString(t, value))
		if got, err := l.Resolve(ctx, "aws-sm:prod/db"); err != nil || got != value {
			t.Errorf("whole %q: got %q, %v", value, got, err)
		}
	}
	t.Setenv("FAKE_AWS_JSON", smString(t, `{"password":"s3cret-value"}`))
	for ref, want := range map[string]string{
		"aws-sm:prod/db#user":    `the secret has no field "user"`,
		"aws-sm:other#password":  "AWS has no such secret",
		"aws-sm:denied#password": "AWS denied access",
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
	if _, err := l.Resolve(ctx, "aws-sm:prod/db#password"); !matches(err, "the AWS CLI (aws) is not installed") {
		t.Errorf("no aws on PATH: err = %v", err)
	}
}
