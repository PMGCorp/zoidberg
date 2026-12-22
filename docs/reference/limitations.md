# Known limitations

- **`min_build` is in the targets file.** A person who can run the tool with another `--config`
  can leave it out, so it stops an out-of-date build, not someone who works around it. Rules have the same limit,
  unless the tool is built with a [shared policy](../guides/teams.md#a-policy-engineers-cant-edit), which takes them from the team's bucket.
  The minimum is compared as a version, so a build with no version (`go run`, or a build made without git information) is refused on a target that sets it.
- **A shared policy can be gone around.** It makes the honest path the only easy one: it does not make a determined
  engineer powerless. It does not stop someone who builds their own tool without the built-in address, or who sets
  `AWS_ENDPOINT_URL` or `AWS_PROFILE` so the tool reads a policy from a server they run. In open mode (not `closed`) a
  new target name that is not in the policy has none of its rules, so someone who also has production's settings and
  credentials can run against it under a new name; `closed` fixes that, and credentials only a CI role holds fix it fully.
  Whoever holds the policy-admin role changes the rules, so a change is as safe as the review of its pull request.
  Every engineer can read the policy. `--unlock` and `--abandon` are not held to it. See
  [a policy engineers can't edit](../guides/teams.md#a-policy-engineers-cant-edit).
- **The recorded identity is what the tool saw.** With `"identity": "sts"` in the shared policy, a run records the name AWS gives its credentials. That is the tool's own answer, written to a place anyone who may write the state prefix can also write, so it is a record and not proof; CloudTrail is the proof. Without `principals`, nothing decides who may do what by it.
  - The tool asks the regional STS address and ignores `AWS_ENDPOINT_URL_STS`, `AWS_ENDPOINT_URL` and a profile's `endpoint_url`, and it ignores `AWS_CA_BUNDLE` and `ca_bundle` for that call. It trusts the system's root certificates. Someone who installs a root CA of their own on their machine and sends the traffic through `HTTPS_PROXY` can still fake the answer, and so what a run says about who ran it. On Linux Go's system roots also read `SSL_CERT_FILE` and `SSL_CERT_DIR`, so those two variables are the same hole: the tool has no fixed set of CAs. This is the same class as someone who builds their own tool.
  - One person who holds two roles is two principals: a record, and later an approval, can't tell them apart. With `principals` in the policy, a rule that wants another person counts two sessions of one role as one person, and two roles as two.
  - An answer to a step handed off by `rules.confirm` under `principals` is kept under its writer's key, and the run takes the writer from the key. That holds only if the bucket's policy lets each principal write under its own key alone (see [the bucket must say it](../guides/teams.md#deciding-by-who-aws-says-it-is)); the sample is untried on real AWS. The same holds for the plan keys (`plans/<digest>/made.json` and `approved.json`), which decide who made and who approved a plan under `principals`; `policy identity --check` tries the bucket's refusal of another principal's key, and has not been run against real AWS by us. The state prefix's `answers` is reserved, so a system can't be called `answers` in the team's store.
  - `principals` in the policy decides who may run on what AWS answers to the tool on the machine, so what is said above about faking that answer holds for it too. It is a guard rail, not a boundary against someone who controls their own machine.
- **Linux and macOS only.** Other systems aren't supported or tested: the run lock uses
  `flock`, and commands and scripts run through a Unix shell.
- **Interrupts.** The first SIGINT (Ctrl-C), SIGTERM or SIGHUP (a dropped ssh session) cancels
  the run's context: a running shell command is killed, the step is recorded as failed, the
  tool exits 130, 143 or 129, and `--resume` continues from it. A Go step stops only if it
  watches its context. A second signal kills the tool at once; the step it interrupted gets no
  audit line, and `--resume` checks it again. A signal the tool started with ignored stays ignored:
  `nohup tool ...` keeps running when the ssh session drops, and so does a background job
  (`tool &`) in a script on SIGINT.
- **Child processes.** Commands run in the tool's process group, so a terminal Ctrl-C reaches
  them and their children, and terminal prompts such as `sudo` and `ssh` work. A signal sent
  only to the tool's process, or a step's timeout, stops the running command and every
  process it started that is still its descendant. Two kinds keep running: processes the
  tool can't signal, such as what `sudo` runs, and ones that left the tree, such as a daemon.
- **Starting services.** A step may start a background process; the step finishes at most
  one second after its command exits, and the process keeps running. Its output pipes are
  closed at that point, so a leftover process that writes to stdout or stderr is killed by
  SIGPIPE. Redirect a service's output, for example to a log file.
- **Secrets.** A system's `Config` (a field of `cli.System`) is for non-secret settings only; resolve secrets from references in
  steps. `op://` references need the 1Password CLI (`op`), and have only been tested against
  a stand-in for it so far. `vault:` references need the Vault CLI (`vault`) and are tested
  against a real Vault dev server. `aws-sm:` references need the AWS CLI (`aws`) and have only
  been tested against a stand-in for it. `gcp-sm:` references need the Google Cloud CLI
  (`gcloud`), have only been tested against a stand-in for it, and can't read regional secrets.
  `azure-kv:` references need the Azure CLI (`az`), have only been tested against a stand-in for
  it, and haven't been tried on Windows.

- **Shared state** is tested against versitygw, an S3 server that answers the conditional
  writes the lock needs as AWS documents. AWS S3, Cloudflare R2 and MinIO themselves have not
  been tried; the guide says what to check on yours.
