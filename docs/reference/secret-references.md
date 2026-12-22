# Secret references

A target's `secrets`, a step's secret settings and a webhook hold a **reference** that names where a
secret lives, never the secret itself. A step resolves the reference when it needs the value, and the value
never reaches an error, the output, the audit log, a state file or a plan. [Secrets](../guides/secrets.md)
explains how to use them; this page lists the forms.

## The forms

| Starts with | Form | Where the secret lives |
|---|---|---|
| `env:` | `env:NAME` | The environment variable `NAME`. |
| `keychain:` | `keychain:service/account` | The macOS Keychain item with that service and account, read with `/usr/bin/security`. |
| `op://` | `op://vault/item/field` | A 1Password item's field, read with the `op` command-line tool. |
| `vault:` | `vault:mount/path#field` | The field of the HashiCorp Vault KV secret at that path, read with the `vault` command-line tool. The path has no `data/` after the mount. See [Secrets in Vault](../guides/secrets.md#secrets-in-vault). |
| `vault-lease:` | `vault-lease:mount/path#field` | The field of a credential that Vault makes for the run that uses it, such as `database/creds/<role>`. Parameters for the request go after a `?`, as `key=value` pairs joined by `&`, before the `#`. Every reference to the same path and parameters in a run is served from one credential, and the run revokes it when it ends. Only for use in a run. See [Credentials made for a run](../guides/secrets.md#credentials-made-for-a-run). |
| `aws-sm:` | `aws-sm:secret#key` | The key of a JSON secret in AWS Secrets Manager, read with the `aws` command-line tool. The secret is a name or an ARN; without `#key` the reference is the whole secret text. `?version-stage=NAME` or `?version-id=ID` before the `#` reads another version. See [Secrets in AWS Secrets Manager](../guides/secrets.md#secrets-in-aws-secrets-manager). |
| `azure-kv:` | `azure-kv:vault/secret#key` | The key of a JSON secret in Azure Key Vault, read with `az`. `/VERSION` after the name reads a version other than the latest; without `#key` the reference is the whole secret. See [Secrets in Azure Key Vault](../guides/secrets.md#secrets-in-azure-key-vault). |
| `gcp-sm:` | `gcp-sm:secret#key` | The key of a JSON secret in Google Cloud Secret Manager, read with `gcloud`. `projects/P/secrets/S` names another project than gcloud's own, and `/versions/V` a version other than the latest; without `#key` the reference is the whole secret. See [Secrets in Google Cloud Secret Manager](../guides/secrets.md#secrets-in-google-cloud-secret-manager). |

An empty secret is an error from every source: it is almost always a variable or an item that wasn't
filled in. A reference itself isn't secret and may be shown, so `config show`, `docs` and the audit log
print it as it is.

In the targets file, a reference in `secrets` or `webhook` is checked when the file is read, and a value there
that doesn't start with one of these is refused. In an inventory's `defaults.secrets`, `{target}` in a
reference stands for the target's name: see [The targets file](targets-file.md#an-inventory).
