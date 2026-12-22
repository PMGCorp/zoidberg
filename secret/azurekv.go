package secret

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/PMGCorp/zoidberg/shell"
)

const azureKVForm = "use azure-kv:vault/secret#key, with /version before the # for a version other than the latest, and no #key for the whole secret"

var (
	azureVault   = regexp.MustCompile(`^[A-Za-z0-9-]{3,24}$`)
	azureSecret  = regexp.MustCompile(`^[A-Za-z0-9-]{1,127}$`)
	azureVersion = regexp.MustCompile(`^[A-Za-z0-9]+$`)
)

// azureKVEnv is what az gets on top of the tool's own environment, so that
// the person's az settings can't leak the secret, change it or make az do
// more than read it.
var azureKVEnv = []string{
	// With file logging on, az writes the response, secret included, to
	// logs/az.log in its config folder.
	"AZURE_LOGGING_ENABLE_LOG_FILE=false",
	// With automatic upgrades on, az upgrades itself after a command. The
	// hyphen is right: az makes the name from its config section,
	// auto-upgrade, and only upper-cases it.
	"AZURE_AUTO-UPGRADE_ENABLE=false",
	"AZURE_EXTENSION_USE_DYNAMIC_INSTALL=no",
	// The warning that characters were left out must show.
	"AZURE_CORE_ONLY_SHOW_ERRORS=false",
	// az writes in the locale's encoding, and in others than UTF-8 changes
	// the value or leaves characters out, with exit status 0.
	"LC_ALL=C",
}

// azureKeyVault reads a secret from Azure Key Vault with
// `az keyvault secret show`, so az's own settings apply: the login, the
// subscription, the cloud, a managed identity and the rest. ref is
//
//	vault/secret[/version][#key]
//
// Without a version it reads the latest. Without a key the secret's text is
// the value. With one, it must be a JSON object and the key a string or a
// number in it, as with vault:. A secret that has expired, or isn't valid
// yet, is read like any other, as Key Vault itself does.
func (l *Local) azureKeyVault(ctx context.Context, ref string) (string, error) {
	if strings.ContainsFunc(ref, unicode.IsControl) {
		return "", errors.New(azureKVForm)
	}
	// az sends a token to whatever host an identifier names, so only the
	// vault's name is taken, and az adds its cloud's domain.
	if strings.HasPrefix(ref, "https://") {
		return "", errors.New("write Azure's secret identifier, https://VAULT.../secrets/NAME/VERSION, as azure-kv:VAULT/NAME/VERSION")
	}
	name, key, hasKey := strings.Cut(ref, "#")
	parts := strings.Split(name, "/")
	if hasKey && key == "" || len(parts) < 2 || len(parts) > 3 ||
		!azureVault.MatchString(parts[0]) || !azureSecret.MatchString(parts[1]) ||
		len(parts) == 3 && !azureVersion.MatchString(parts[2]) {
		return "", errors.New(azureKVForm)
	}
	// --flag=value, and names that hold no @, so az reads none of them as a
	// flag or as a file.
	argv := []string{"keyvault", "secret", "show", "--vault-name=" + parts[0], "--name=" + parts[1]}
	if len(parts) == 3 {
		argv = append(argv, "--version="+parts[2])
	}
	argv = append(argv, "--output=json")

	executor := l.Exec
	if executor == nil {
		executor = shell.Exec{}
	}
	// Without the environment the secret could end up in az's log file.
	runner, ok := executor.(shell.EnvRunner)
	if !ok {
		return "", errors.New("the executor can't set a command's environment, which reading from Key Vault needs")
	}
	out, stderr, err := runner.RunEnv(ctx, append(os.Environ(), azureKVEnv...), "az", argv...)
	if errors.Is(err, exec.ErrNotFound) {
		return "", errors.New("the Azure CLI (az) is not installed")
	}
	if exit, ok := errors.AsType[*shell.ExitError](err); ok {
		if said := azureKVError(string(exit.Stderr), parts[0]); said != nil {
			return "", said
		}
	}
	if err != nil {
		return "", err
	}
	if !utf8.Valid(out) || strings.Contains(string(stderr), "Unable to encode the output with") {
		return "", errors.New("az didn't write the secret as UTF-8, so it may not be the value stored")
	}
	return azureKVValue(out, key, hasKey)
}

// azureKVError is az's error in our words, or nil for one we have no words
// for, whose own then show. The code is read right after "ERROR: " at the
// start of a line, or from the inner error: the message holds names, which
// can be any words. A code such as Forbidden has many causes, so advice is
// given only for text that names its cause.
func azureKVError(stderr, vault string) error {
	text := "\n" + stderr
	switch {
	case strings.Contains(text, "\nERROR: Please run 'az login' to setup account."):
		return errors.New("az is not logged in: run az login")
	case strings.Contains(text, "\nERROR: (SecretNotFound) "):
		return errors.New("Key Vault has no such secret, or no such version of it")
	// az lower-cases the host. Every cloud's vault domain starts with
	// vault, which the login's host doesn't.
	case strings.Contains(text, "Failed to resolve '"+strings.ToLower(vault)+".vault."):
		return errors.New("az couldn't find the vault's address: there may be no such vault, or the network or DNS is down")
	}
	_, msg, ok := strings.Cut(text, "\nERROR: (Forbidden) ")
	if !ok {
		return nil
	}
	_, after, ok := strings.CutLast(msg, "\nInner error: ")
	if !ok {
		return nil
	}
	var inner struct {
		Code string `json:"code"`
	}
	if json.UnmarshalDecode(jsontext.NewDecoder(strings.NewReader(after)), &inner) != nil {
		return nil
	}
	switch inner.Code {
	case "ForbiddenByRbac":
		return errors.New("Key Vault denied access: you need the role Key Vault Secrets User on the vault or the secret")
	case "AccessDenied":
		return errors.New("Key Vault denied access: the vault's access policy must give you the secret permission get")
	case "ForbiddenByFirewall":
		return errors.New("the vault's firewall refused your address")
	case "ForbiddenByConnection":
		return errors.New("the vault's public network access is off: reach it through its private endpoint")
	case "SecretDisabled":
		return errors.New("that version of the secret is disabled")
	}
	return nil
}

// azureKVValue is the value in the JSON of az keyvault secret show. The
// secret is in out, so nothing from it goes into an error.
func azureKVValue(out []byte, key string, hasKey bool) (string, error) {
	var doc struct {
		Value *string `json:"value"`
	}
	if err := json.Unmarshal(out, &doc); err != nil || doc.Value == nil {
		return "", errors.New("can't read the output of az keyvault secret show")
	}
	if !hasKey {
		return *doc.Value, nil
	}
	return jsonField([]byte(*doc.Value), key)
}
