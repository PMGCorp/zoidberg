package secret

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"unicode"

	"github.com/PMGCorp/zoidberg/shell"
)

const awsSMForm = "use aws-sm:secret-name#key or aws-sm:arn:aws:secretsmanager:region:account:secret:name#key, with ?version-stage=NAME or ?version-id=ID before the # for a version other than the current one, and no #key for the whole secret"

// awsSecretsManager reads a secret from AWS Secrets Manager with
// `aws secretsmanager get-secret-value`, so the CLI's own settings apply: the
// profile, SSO or access keys, AWS_REGION and the rest. ref is
//
//	secret[?version-stage=NAME|?version-id=ID][#key]
//
// where secret is a name or an ARN. A name holds only the characters in
// awsNameChar, so the first ? and the first # end it, and the key is whatever
// follows the first #. Without a key the whole SecretString is the value. With
// one, SecretString must be a JSON object and the key a string or a number in
// it, as with vault:.
func (l *Local) awsSecretsManager(ctx context.Context, ref string) (string, error) {
	bad := errors.New(awsSMForm)
	if strings.ContainsFunc(ref, unicode.IsControl) {
		return "", bad
	}
	rest, key, hasKey := strings.Cut(ref, "#")
	id, query, hasQuery := strings.Cut(rest, "?")
	if hasKey && key == "" {
		return "", bad
	}
	region, ok := awsSecretID(id)
	if !ok {
		return "", bad
	}
	// --name=value, so that no value can be read as a flag.
	argv := []string{"secretsmanager", "get-secret-value", "--secret-id=" + id}
	if hasQuery {
		name, value, ok := strings.Cut(query, "=")
		if !ok || (name != "version-stage" && name != "version-id") || value == "" || !awsChars(value) {
			return "", errors.New("after ? use version-stage=NAME or version-id=ID, one of them: " + awsSMForm)
		}
		argv = append(argv, "--"+name+"="+value)
	}
	if region != "" {
		argv = append(argv, "--region="+region)
	}
	// An explicit --output, so a profile's or AWS_DEFAULT_OUTPUT's own does
	// not change what is read.
	argv = append(argv, "--output=json")

	out, _, err := l.run(ctx, "aws", argv...)
	if errors.Is(err, exec.ErrNotFound) {
		return "", errors.New("the AWS CLI (aws) is not installed")
	}
	if exit, ok := errors.AsType[*shell.ExitError](err); ok {
		// AWS's own text names the call and the error, never the secret, but it
		// does name the secret asked for, which may have any word in its name
		// (prod/expired-certs). So a service error is told by its code, the
		// word in parentheses after "An error occurred", and only an error the
		// CLI makes itself, which has no code and names no secret, by its words.
		stderr := string(exit.Stderr)
		switch code := awsErrorCode(stderr); code {
		case "AccessDeniedException":
			return "", errors.New("AWS denied access: your login may not be allowed secretsmanager:GetSecretValue on that secret, or kms:Decrypt on the key that protects it")
		case "ExpiredTokenException", "UnrecognizedClientException", "InvalidClientTokenId":
			return "", errAWSLogin
		case "ResourceNotFoundException":
			hint := ""
			if region == "" {
				hint = ", or it is in another region than your AWS settings use (use its ARN, or set AWS_REGION)"
			}
			return "", errors.New("AWS has no such secret, or no such version of it" + hint)
		case "InvalidRequestException":
			if strings.Contains(stderr, "marked for deletion") {
				return "", errors.New("the secret is scheduled for deletion, so AWS won't give its value")
			}
		case "":
			msg := strings.ToLower(stderr)
			switch {
			case strings.Contains(msg, "unable to locate credentials"), strings.Contains(msg, "error loading sso token"),
				strings.Contains(msg, "sso session"), strings.Contains(msg, "token has expired"):
				return "", errAWSLogin
			case strings.Contains(msg, "must specify a region"):
				return "", errors.New("no AWS region: set AWS_REGION, or a region in your AWS profile")
			}
		}
	}
	if err != nil {
		return "", err
	}
	return awsSecretValue(out, key, hasKey)
}

var errAWSLogin = errors.New("AWS doesn't accept your login, which may be missing or expired: run aws sso login, or aws configure")

// awsErrorCode is the code in "An error occurred (Code) when calling ...", or
// "" for an error that didn't come from the service.
func awsErrorCode(stderr string) string {
	_, rest, ok := strings.Cut(stderr, "An error occurred (")
	if !ok {
		return ""
	}
	code, _, _ := strings.Cut(rest, ")")
	return code
}

// awsSecretValue is the value in the JSON of get-secret-value. The secret is
// in out, so nothing from it goes into an error.
func awsSecretValue(out []byte, key string, hasKey bool) (string, error) {
	var doc struct {
		SecretString *string `json:"SecretString"`
		SecretBinary *string `json:"SecretBinary"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return "", errors.New("can't read the output of aws secretsmanager get-secret-value")
	}
	if doc.SecretString == nil {
		if doc.SecretBinary != nil {
			return "", errors.New("the secret is binary, which a reference can't carry: store it as text")
		}
		return "", errors.New("can't read the output of aws secretsmanager get-secret-value")
	}
	if !hasKey {
		return *doc.SecretString, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(bytes.TrimSpace([]byte(*doc.SecretString)), &fields); err != nil || fields == nil {
		return "", errors.New("the secret isn't a JSON object, so use the reference without #key for its whole value")
	}
	return pickField(fields, key)
}

// awsSecretID checks a secret name or ARN and returns the region an ARN names,
// so the CLI asks there, not in its default region. A name has no colon: only
// an ARN may, which also keeps a value such as file://x, which the CLI would
// read as a file, from being passed on.
func awsSecretID(id string) (region string, ok bool) {
	if !strings.HasPrefix(id, "arn:") {
		return "", awsChars(id)
	}
	// arn:partition:secretsmanager:region:account:secret:name
	parts := strings.SplitN(id, ":", 7)
	if len(parts) != 7 || parts[2] != "secretsmanager" || parts[5] != "secret" {
		return "", false
	}
	if !awsChars(parts[1]) || !awsChars(parts[3]) || !awsChars(parts[4]) || !awsChars(parts[6]) {
		return "", false
	}
	return parts[3], true
}

// awsChars reports whether s is not empty and holds only the characters of a
// Secrets Manager name (letters, digits and /_+=.@-), a region or an account.
func awsChars(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/_+=.@-", r))
	})
}
