package secret

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os/exec"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/PMGCorp/zoidberg/shell"
)

const gcpSMForm = "use gcp-sm:secret#key or gcp-sm:projects/P/secrets/S#key, with /versions/V before the # for a version other than the latest, and no #key for the whole secret"

var (
	gcpProject = regexp.MustCompile(`^[a-z0-9][a-z0-9.:-]*$`)
	gcpSecret  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]*$`)
	gcpVersion = regexp.MustCompile(`^([0-9]+|[A-Za-z][A-Za-z0-9_-]*)$`)
)

// gcpSecretManager reads a secret from Google Cloud Secret Manager with
// `gcloud secrets versions access`, so gcloud's own settings apply: the
// account, the project, impersonation and the rest. ref is
//
//	[projects/P/secrets/]secret[/versions/V][#key]
//
// Without a project gcloud's own is used, and without a version the latest.
// Without a key the secret's bytes are the value. With one, they must be a
// JSON object and the key a string or a number in it, as with vault:.
func (l *Local) gcpSecretManager(ctx context.Context, ref string) (string, error) {
	if strings.ContainsFunc(ref, unicode.IsControl) {
		return "", errors.New(gcpSMForm)
	}
	name, key, hasKey := strings.Cut(ref, "#")
	if hasKey && key == "" {
		return "", errors.New(gcpSMForm)
	}
	project, secret, version, err := gcpName(name)
	if err != nil {
		return "", err
	}
	argv := []string{"secrets", "versions", "access", version, "--secret=" + secret}
	if project != "" {
		argv = append(argv, "--project="+project)
	}
	argv = append(argv,
		// private keeps the output out of gcloud's own log file (logs/ in its
		// config folder), which otherwise gets a copy of everything written
		// to stdout. The command's default format has it; --format=json alone
		// would drop it.
		"--format=json[private]",
		// Never ask: a prompt takes its default.
		"--quiet",
		// The person's gcloud settings must not hide the error or the value,
		// or write the response, which holds the secret, to stderr.
		"--verbosity=error", "--no-log-http", "--user-output-enabled")

	out, _, err := l.run(ctx, "gcloud", argv...)
	if errors.Is(err, exec.ErrNotFound) {
		return "", errors.New("the Google Cloud CLI (gcloud) is not installed")
	}
	if exit, ok := errors.AsType[*shell.ExitError](err); ok {
		if said := gcpError(string(exit.Stderr), project); said != nil {
			return "", said
		}
	}
	if err != nil {
		return "", err
	}
	return gcpSecretValue(out, key, hasKey)
}

// gcpName splits a secret's name into its project ("" for gcloud's own), id
// and version.
func gcpName(name string) (project, secret, version string, err error) {
	parts := strings.Split(name, "/")
	version = "latest"
	if len(parts) >= 3 && parts[0] == "projects" && parts[2] == "locations" {
		return "", "", "", errors.New("regional secrets (projects/P/locations/L/...) are not supported")
	}
	if len(parts) >= 4 && parts[0] == "projects" && parts[2] == "secrets" {
		project, parts = parts[1], parts[3:]
		if !gcpProject.MatchString(project) {
			return "", "", "", errors.New(gcpSMForm)
		}
	}
	if len(parts) == 3 && parts[1] == "versions" {
		version, parts = parts[2], parts[:1]
	}
	if len(parts) != 1 || !gcpSecret.MatchString(parts[0]) || !gcpVersion.MatchString(version) {
		return "", "", "", errors.New(gcpSMForm)
	}
	return project, parts[0], version, nil
}

const gcpErrorLine = "ERROR: (gcloud.secrets.versions.access) "

// gcpError is gcloud's error in our words, or nil for one we have no words
// for, whose own then show. An error from the service starts with its status,
// such as NOT_FOUND:, right after the command, where no name of a secret or a
// project can put one. A status or an opening can have many causes, so advice
// is given only for text that names its cause. Every phrase looked for holds a
// space, which a name can't; invalid_grant is read only beside one.
func gcpError(stderr, project string) error {
	// gcloud may print warnings before the error.
	_, msg, ok := strings.Cut("\n"+stderr, "\n"+gcpErrorLine)
	if !ok {
		return nil
	}
	code, _, ok := strings.Cut(msg, ":")
	if !ok || code == "" || strings.Trim(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZ_") != "" {
		code = ""
	}
	apiOff := strings.Contains(msg, "has not been used in project")
	// gcloud puts this before the service's own message, whatever it says.
	if strings.Contains(msg, "Failed to impersonate") {
		if code == "PERMISSION_DENIED" && !apiOff {
			return errors.New("Google Cloud refused gcloud's impersonation of a service account: you need roles/iam.serviceAccountTokenCreator on it")
		}
		return nil
	}
	login := errors.New("Google Cloud doesn't accept your login, which may be missing or expired: run gcloud auth login")
	switch code {
	case "NOT_FOUND":
		hint := ""
		if project == "" {
			hint = ", or gcloud's project is not the one you mean (name it: gcp-sm:projects/P/secrets/S)"
		}
		return errors.New("Google Cloud has no such secret, or no such version of it" + hint)
	case "PERMISSION_DENIED":
		switch {
		case apiOff:
			return errors.New("the Secret Manager API is not enabled in that project")
		case strings.Contains(msg, "'secretmanager.versions.access' denied"):
			return errors.New("Google Cloud denied access: you need roles/secretmanager.secretAccessor on that secret (or it may not exist)")
		}
	case "UNAUTHENTICATED":
		return login
	case "FAILED_PRECONDITION":
		switch {
		case strings.Contains(msg, "in DISABLED state"):
			return errors.New("that version of the secret is disabled")
		case strings.Contains(msg, "in DESTROYED state"):
			return errors.New("that version of the secret is destroyed")
		}
	case "":
		switch {
		case strings.Contains(msg, "do not currently have an active account"),
			// A network or policy failure also stops a refresh.
			strings.Contains(msg, "There was a problem refreshing") && strings.Contains(msg, "invalid_grant"),
			strings.Contains(msg, "There was a problem reauthenticating"),
			strings.Contains(msg, "Reauthentication failed"),
			strings.Contains(msg, "does not have any valid credentials"):
			return login
		case strings.Contains(msg, "Failed to find attribute [project]"):
			return errors.New("gcloud has no project set: run gcloud config set project, or name it: gcp-sm:projects/P/secrets/S")
		}
	}
	return nil
}

// gcpSecretValue is the value in the JSON of gcloud secrets versions access.
// The secret is in out, so nothing from it goes into an error. The data is
// base64, so the bytes come back as stored.
func gcpSecretValue(out []byte, key string, hasKey bool) (string, error) {
	bad := errors.New("can't read the output of gcloud secrets versions access")
	var doc struct {
		Payload *struct {
			Data string `json:"data"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(out, &doc); err != nil || doc.Payload == nil {
		return "", bad
	}
	// gcloud writes the URL-safe alphabet; take either.
	data := strings.NewReplacer("-", "+", "_", "/").Replace(strings.TrimRight(doc.Payload.Data, "="))
	value, err := base64.RawStdEncoding.DecodeString(data)
	if err != nil {
		return "", bad
	}
	if !hasKey {
		return string(value), nil
	}
	var fields map[string]json.RawMessage
	if !utf8.Valid(value) || json.Unmarshal(value, &fields) != nil || fields == nil {
		return "", errors.New("the secret isn't a JSON object, so use the reference without #key for its whole value")
	}
	return pickField(fields, key)
}
