---
linkTitle: Configuration
weight: 10
---

# Flux Mirror Config

The `Config` API defines what `flux mirror` mirrors and how it authenticates to
the registries involved. A single config lists the registry **hosts** to
authenticate, the **OCI artifacts** to copy between OCI registries, and the
**Helm charts** to pull from HTTP/S Helm repositories and publish to an OCI
registry. Config files support `${VAR}` environment substitution in field keys
and values; every referenced environment variable must be set when the config
is loaded. Use the global `--no-envsubst` flag to disable substitution and parse `${VAR}` strings literally.

Sources can be OCI registries or HTTP/S Helm repositories; destinations are
always OCI registries.

The config shape is published as a JSON Schema in
[`config-v1beta2.json`](config-v1beta2.json); the deprecated
[`config-v1beta1.json`](config-v1beta1.json) remains published for existing
configs. It is consumed by
[`flux mirror sync`](sync.md), [`flux mirror login`](login.md),
and [`flux mirror secret`](secret.md).

## Example

The following config mirrors a container image and a Helm chart, and
authenticates to the destination registry with a per-host credential:

```yaml
apiVersion: mirror.plugin.fluxcd.io/v1beta2
kind: Config
artifacts:
  - source: docker.io/stefanprodan/podinfo
    destination: quay.io/my-org/podinfo
    selector:
      semver: "6.x"
      limit: 2
    includeReferrers: true
    verify:
      provider: cosign
      minAge: 48h
      matchOIDCIdentity:
        - issuer: https://token.actions.githubusercontent.com
          subject: ^https://github\.com/stefanprodan/.*$
charts:
  - name: podinfo
    source: https://stefanprodan.github.io/podinfo
    destination: oci://quay.io/my-org/charts
    selector:
      semver: "6.x"
      limit: 2
hosts:
  - host: quay.io
    credential:
      username: 'my-org+robot-user'
      value: ${QUAY_TOKEN}
```

In the above example:

- The image at `docker.io/stefanprodan/podinfo` is mirrored to
  `quay.io/my-org/podinfo`. The two highest `6.x` tags are selected, their cosign
  signatures, SBOMs, and attestations are mirrored alongside them, and each tag
  is verified against the listed GitHub Actions OIDC identity (and required to be
  at least 48h old) before it is copied.
- The `podinfo` Helm chart is pulled from the HTTP/S repository at
  `https://stefanprodan.github.io/podinfo` and published as an OCI Helm chart to
  `quay.io/my-org/charts/podinfo`. The two highest `6.x` versions are mirrored.
- Requests to `quay.io` authenticate with the Quay robot token read from the
  `QUAY_TOKEN` environment variable, presented as a username/password pair
  because `credential.username` is set.

You can run this with:

```bash
flux mirror sync ./config.yaml
```

## Writing a Config spec

A config is a single YAML document with `apiVersion: mirror.plugin.fluxcd.io/v1beta2`,
`kind: Config`, and any of the `artifacts`, `charts`, and `hosts` lists.

At least one `artifacts` or `charts` entry is required, except for
[`flux mirror login`](login.md) and
[`flux mirror secret`](secret.md), which read only the `hosts` section
and accept a `hosts`-only config.

### API version

`mirror.plugin.fluxcd.io/v1beta2` is the current `apiVersion`. The previous
`mirror.plugin.fluxcd.io/v1beta1` is deprecated: a config that still declares it
still loads (it is converted to v1beta2 in memory), but prints a migration
warning. v1beta2 is a breaking change that adds an optional `credential.type`
(defaults to `jwt`), renames the credential claims (`aud`→`audiences`,
`iss`→`issuer`, `sub`→`subject`, `exp`→`expiration`), moves
`hosts[].username` under `credential`, renames the SPIFFE credential provider
(`jwt-svid`→`spiffe`), and replaces the `.tls` serverAuth/clientAuth blocks with
`.tls.path` (a directory),
inline `.ca.crt`, `.tls.crt`, and `.tls.key` values, or `.tls.spiffe.serverIDs`
(SPIFFE mutual TLS). Update the `apiVersion` and the
renamed fields to silence the warning. Inline v1beta1 `.tls` values and SPIFFE
`serverAuth` with `clientAuth: x509-svid` convert automatically; per-file paths,
one-sided SPIFFE, and `authorizeAny` fail with a migration error and must be
rewritten as `.tls.path`, inline certificate fields, or `.tls.spiffe`.

### Artifacts

`.artifacts` is an optional field that lists OCI artifacts to mirror between OCI
registries. The manifest and every referenced blob are copied byte-for-byte,
preserving digests; multi-arch images are mirrored faithfully as manifest lists,
with no platform filtering.

An entry handles any OCI-addressable content: container images, OCI Helm charts,
Flux OCI artifacts, or anything else stored in an OCI registry. To mirror a Helm
chart that is published to an HTTP/S Helm repository (and not yet in an OCI
registry), use [`.charts`](#charts) instead.

Each entry has two required fields:

- `.source`, the OCI repository the artifact is pulled from, written without a
  scheme (e.g. `ghcr.io/fluxcd/flux-cli`).
- `.destination`, the OCI repository the artifact is pushed to, written without a
  scheme. By default, selected tags are mirrored to the same tag at the destination.

It also has optional fields documented below: `.selector`
([Tag selection](#tag-selection)), `.retag` ([Retagging](#retagging)),
`.includeReferrers` ([Referrers](#referrers)),
`.verify` ([Signature verification](#signature-verification)), `.hooks`
([Pre-copy hooks](#pre-copy-hooks)), `.overwrite`
([Overwrite and drift behavior](#overwrite-and-drift-behavior)), 
`.ignoreDriftForExitCode` ([Overwrite and drift behavior](#overwrite-and-drift-behavior)) and
`.destinationType` ([Publishing to a Helm repository](#publishing-to-a-helm-repository)).

```yaml
artifacts:
  - source: ghcr.io/fluxcd/flux-cli
    destination: quay.io/example/flux-cli
    selector:
      semver: ">=2.7.0 <3.0.0"
      limit: 10
    includeReferrers: true
    ignoreDriftForExitCode: true
```

#### Tag selection

`.artifacts[].selector` is a required field that decides which tags of the
source repository are mirrored. It runs as a four-step pipeline — a regex
prefilter, a semver range filter, a sort, then a limit — always ordering highest
first and keeping the top N. The field offers the following subfields:

- `.regex`, an optional [Go regular expression](https://pkg.go.dev/regexp/syntax)
  prefilter applied to every tag before the sort and semver steps. It has a
  required `.pattern` (tags that do not match are dropped) and an optional
  `.extract` replacement string referencing named capture groups (e.g.
  `$version`). When `.extract` is set, the extracted value — not the raw tag — is
  used as the comparison key, so tags with prefixes or suffixes can still feed
  into a semver or numerical sort.
- `.semver`, an optional [semver range](https://github.com/Masterminds/semver#checking-version-constraints)
  (e.g. `>=2.7.0 <3.0.0` or `6.x`). Tags whose comparison key is not a valid
  semantic version are dropped.
- `.sortBy`, the sort strategy. The default is `semver`.
- `.limit`, how many tags to mirror, taken from the top of the sorted result. It
  defaults to `1`; `0` disables the cap and mirrors every matching tag.
- `.tags`, an optional list of exact tags to mirror. It replaces the pipeline
  and cannot be combined with `.regex`, `.semver`, `.sortBy` or `.limit`.

The supported sort strategies are:

- `semver` parses each tag as a semantic version and orders by semver
  precedence. Tags that do not parse are silently dropped; use `.regex` to
  control what qualifies.
- `alphabetical` orders tags lexicographically. This suits tags shaped like
  `RELEASE.2024-11-12T08-30-15Z`, where lexical order matches chronological
  order.
- `numerical` parses each tag as a number and orders numerically. Tags that do
  not parse are silently dropped; this is typically paired with `.regex` to
  extract a numeric portion from a composite tag.

For example, to select the highest five tags by an embedded timestamp:

```yaml
selector:
  regex:
    pattern: '^.+-[0-9a-f]+-(?P<ts>\d+)$'
    extract: '$ts'
  sortBy: numerical
  limit: 5
```

To mirror a fixed set of tags, list them in `.tags` instead:

```yaml
selector:
  tags: ["9.5.6", "9.5.5"]
```

With `.tags`, the source repository's tags are not listed, so planning cost
does not grow with the size of the repository. A listed tag that does not exist
at the source fails that tag's job.

#### Retagging

`.artifacts[].retag.template` maps each selected source tag to an OCI
destination tag. It is supported only with `destinationType: oci`, not for
`charts` or Artifactory Helm destinations. For example:

```yaml
artifacts:
  - source: registry.example.com/app
    destination: mirror.example.com/app
    selector:
      regex:
        pattern: '^v?(?P<version>[0-9]+\.[0-9]+\.[0-9]+-r[0-9]+)$'
        extract: '$version'
      semver: ">=1.20.0-0"
    retag:
      template: '{{ .Groups.version }}-t{{ base36pad 9 .EpochMs }}'
```

The template supports literal text and these Go template actions:

- `{{ .Tag }}` is the original source tag, including any prefix.
- `{{ .Groups.version }}` is a named capture from `selector.regex.pattern`.
  The named group must exist and must not be empty for a selected tag.
- `{{ base36 .Epoch }}` encodes the sync start timestamp in Unix seconds, and
  `{{ base36 .EpochMs }}` encodes that same instant in Unix milliseconds.
- `{{ base36pad .Epoch }}` encodes seconds and left-pads to seven base36 digits.
  An explicit width from 1 to 128 can precede either field. Milliseconds require
  an explicit width, for example `{{ base36pad 9 .EpochMs }}`. Rendering fails
  if the timestamp does not fit in the chosen width.
  Use a letter prefix such as `t` to keep the suffix alphanumeric for SemVer
  comparison even if the padded timestamp contains only digits.

When migrating `-t` tags created with seconds-based epochs or unpadded
timestamps, use a lexically later prefix such as `-u{{ base36pad 9 .EpochMs }}`
to keep new tags ordered after old tags of the same source version.

Other actions, pipelines, conditionals, and functions are not supported. The
rendered tag must satisfy OCI tag syntax. Selected tags that require copying
must not map to the same destination tag within an entry. An overwrite also
fails planning if it would change a destination tag reused by another selected
source tag with a different digest.
For OCI Helm charts, retagging does not change `Chart.yaml` metadata; Helm
clients may require the destination tag to match the chart version.

The destination repository is listed using destination credentials. If any
destination tag has the same digest as the source, that tag is reported as
`up-to-date` and no new tag is pushed, regardless of its name. Otherwise, a new
destination tag is rendered and compared before hooks and copy. Drift and
`overwrite` apply if the newly rendered destination tag already exists with
different content. Two runs in the same second may generate the same tag; ECR
immutable tag policies can still reject an overwrite.

A digest match does not establish who created the destination tag or which
verification policy ran. It skips pre-copy hooks and reuses the existing
destination tag. With `includeReferrers: true`, the run still copies missing
referrers for the matched digest. Before reuse, the run checks that the tag
still points to the expected digest. A tag that moved or disappeared fails the
job. If a newly mapped tag has drifted and overwrite is disabled, the run
does not copy referrers for that tag. Destination tags are checked during entry
planning: if the destination does not yet have a digest, multiple selected
source tags with that digest are each copied under their mapped tags. Each
destination tag's digest is resolved at most once during matching for an entry.
Listing and digest reads still require registry permissions and can be costly
for repositories with many tags. `--dry-run`
performs the same checks and reports the mapped tag without copying.

#### Referrers

`.artifacts[].includeReferrers` is an optional field that, when `true`, also
mirrors the referrers of each selected tag — cosign signatures, SBOMs, and
attestations attached via the [OCI 1.1 referrers API](https://github.com/opencontainers/distribution-spec/blob/main/spec.md#listing-referrers).
It defaults to `false`.

#### Publishing to a Helm repository

`.artifacts[].destinationType` selects the kind of destination. It is `oci`
(the default) or `artifactory`. With `artifactory`, an OCI Helm chart is
downloaded from `.source` and published as a `.tgz` to a JFrog Artifactory Helm
repository over HTTP(S); Artifactory regenerates the repository `index.yaml`.
Container images and other non-chart artifacts are rejected: the entry fails at
plan time (also with `--dry-run`) when the first selected tag is not a Helm chart.

With `artifactory`, `.destination` is the repository directory URL. The scheme is
optional and defaults to `https`; `http://` is accepted only with `--insecure`.
The file name is generated as `<chart name>-<version>.tgz` from the chart's
config blob, and nothing else is appended, so add any chart directory to the
destination yourself:

```yaml
artifacts:
  - source: ghcr.io/stefanprodan/charts/podinfo
    destination: example.jfrog.io/artifactory/helm-local/podinfo
    destinationType: artifactory
    selector:
      semver: ">=6.9.0"
```

The chart version in the config blob must equal the tag (with `_` read as `+`);
a mismatch fails only that tag. Existing files are compared by SHA-256: equal
files are skipped, different files are reported as drift unless `overwrite` is
set. Artifactory may forbid overwriting, which surfaces as a `403` error.
`.includeReferrers` is not supported with `artifactory`, and signatures are not
copied. [`.verify`](#signature-verification) is supported and the chart is then
downloaded by the verified digest.

Authentication reuses [`hosts`](#hosts) for the destination host, using entries
whose [`direction`](#host-direction) is `destination` or `both`: a credential
without `credential.username` is sent as a bearer token, and a credential with
`credential.username` uses Basic auth. Cloud `provider` hosts are not supported
and fail the entry.

#### Signature verification

`.artifacts[].verify` is an optional field that verifies the source artifact's
signature before any tag is copied. Every selected tag is verified at plan time;
if a selected tag has no matching valid signature, planning fails for that entry
and no copy job is scheduled. The field offers three subfields:

- `.provider`, the verification provider. It must be `cosign`. Verification uses
  [Cosign keyless bundles](https://docs.sigstore.dev) attached to the source
  artifact as OCI referrers, so the signing side must publish them as referrers.
- `.matchOIDCIdentity`, a list of accepted Fulcio certificate identities. Each
  entry provides an `.issuer` (the OIDC issuer URL, e.g.
  `https://token.actions.githubusercontent.com`) and a `.subject` (a Go regular
  expression matched against the certificate subject alternative name). The
  entries are evaluated in an OR fashion: a signature is accepted when any one
  identity matches.
- `.minAge`, an optional [duration](https://pkg.go.dev/time#ParseDuration) that
  requires a signature to be at least this old, measured from its verified
  transparency-log (Rekor) integrated timestamp. Tags whose signatures are valid
  but too recent are reported as `skipped` (reason `signature-too-new`) and not
  copied; signatures without an enforceable verified integrated timestamp fail
  verification. Use this to let signatures settle in the transparency log before
  mirroring.

```yaml
artifacts:
  - source: ghcr.io/stefanprodan/podinfo
    destination: quay.io/my-org/podinfo
    selector:
      semver: "*"
      limit: 1
    includeReferrers: true
    verify:
      provider: cosign
      minAge: 168h # 7 days
      matchOIDCIdentity:
        - issuer: https://token.actions.githubusercontent.com
          subject: ^https://github\.com/stefanprodan/.*$
```

#### Pre-copy hooks

`.artifacts[].hooks.pre` is an optional ordered list of checks that run after
the source/destination comparison and before copying a tag. Providers are
`cosign`, which verifies keyless or key-based signatures and attestations, and
`wizcli`, which scans the image with the Wiz CLI (see [Wiz CLI
scans](#wiz-cli-scans)). Steps run in order and the first step that denies,
skips, or fails stops the chain.

`.charts[].hooks.pre` is also an optional ordered list, but its only provider is
`helm`: it verifies the chart's PGP-signed `.prov` provenance file from the
traditional HTTP/S Helm repository. The public key is supplied inline in
`helm.publicKey`.

Hooks run only for tags or chart versions that will be copied or overwritten.
They are not run for up-to-date or drifted items, or under `--dry-run` (an
up-to-date item lists its steps as skipped).

Each step has a unique lowercase `.name`, a `.provider`, and exactly the
configuration block named after that provider; a missing or misplaced block is
rejected. Artifacts cannot use the chart-only `helm` provider. A chart cannot
use `cosign` or `wizcli`. An artifact entry cannot combine `verify:` and
`hooks.pre`, because that would verify each tag twice.

A `cosign` step has two independent parts. Discovery finds where a signature or
an attestation is stored, and verification decides what to trust. A signature is
discovered through the OCI 1.1 referrers API first, falling back to cosign's
legacy `sha256-<digest>.sig` tag, so both storage layouts work with either kind of
trust. The trust is set in the config: `matchOIDCIdentity` is keyless (a Fulcio
certificate identity) and `publicKey` is key-based. A signature of the other kind
is denied.

| Signature stored in | Keyless (`matchOIDCIdentity`) | Key-based (`publicKey`) |
|---|---|---|
| OCI referrers | supported | supported |
| legacy `.sig` tag | supported | supported |

| Attestation stored in | Keyless (`matchOIDCIdentity`) | Key-based (`publicKey`) |
|---|---|---|
| OCI referrers | supported | supported |
| legacy `.att` tag | supported | supported |

A `cosign` step always verifies the digest the tag points at with
`cosign.signature` and optionally requires `cosign.attestations`. This is the
image index for a multi-arch image, or the manifest for a single-platform image
or OCI Helm chart. `cosign.platform` optionally adds verification for explicitly
listed platform manifests; it does not replace verification of the tag's digest.
A platform without a variant matches any variant. A platform missing from the
index, or a tag that is not an index when `platform` is set, is an error handled
by `.onError`.

The top-level signature policy and each platform policy are independent. Each
attestation also names its own trust in full; nothing is inherited.

- `signature` is the signature to verify, always checked first. It needs exactly
  one of:
  - `matchOIDCIdentity`, a list of Fulcio certificate identities with the same
    issuer and subject-regexp rules as [`verify`](#signature-verification).
  - `publicKey`, an inline PEM public key (ECDSA, RSA or Ed25519) that must have
    made the signature, for artifacts signed with `cosign sign --key`. Obtain
    the key from the publisher. The report carries the key's SHA-256 fingerprint
    as `key`.

  `signature.tlog` defaults to `true`, requiring a verified Rekor entry and its
  timestamp. For publishers that provide a public key but no usable Rekor entry,
  set `tlog: false` alongside `publicKey`. The hook still verifies the signature
  and its binding to the digest. With `tlog: false`, `minAge` must be omitted.
  Each signature policy, including `platform.signature`, sets its own `tlog`.

  `signature.minAge` is an optional duration that defers valid signatures until
  their verified Rekor integrated time is old enough; too-new signatures yield
  `skipped` with reason `signature-too-new`. A signature without a verified Tlog
  timestamp fails when `minAge` is configured. It applies to the signature only.
- `attestations` is an optional list of attestations that must be attached to
  the digest. Top-level attestations apply to the tag's digest;
  `platform.attestations` apply to each selected platform digest. Each entry has
  a `type` and its own `matchOIDCIdentity` or `publicKey`. Attestation
  verification requires Rekor. The attestation signer is often not the image
  signer (for example the SLSA generator), which is why it is set per entry; when
  they are the same, write the identity once and reuse it with a YAML anchor. A
  `type` is a short alias, `spdx` (`https://spdx.dev/Document`), `slsa-provenance`
  (`https://slsa.dev/provenance/v1`) or `cyclonedx` (`https://cyclonedx.org/bom`),
  or a full predicate type URI such as `https://slsa.dev/provenance/v0.2` or
  `https://apko.dev/image-configuration`; two entries that mean the same type are
  rejected. The check runs after the signature check and denies the tag when a
  listed type is missing or does not verify. The predicate type is read from the
  verified in-toto statement, which must be about the digest being verified, and
  not from the registry's annotations, which are not signed. Attestations are
  discovered from OCI referrers first, by the requested predicate type, then
  from cosign's `sha256-<digest>.att` tag if no matching referrer candidate
  exists. A referrer candidate that matches the requested type but fails
  verification denies the tag; it does not fall back to the tag. A matching
  candidate is verified from its signed DSSE statement, not from its annotations.
  Only the listed types are checked: other attestations attached to the image
  are neither required nor verified.

The work units of a `cosign` step are one for the tag's digest and one per
platform, so `concurrency` and `retries` count them. When platform checks are
configured, the tag's digest is reported as the `artifact` unit, followed by
each platform under `steps[].units[]` with its own verification. Without
platform checks, the step is one unnamed unit and its result has no `units`.

Common step controls are optional:

- `.timeout` is the execution budget per work unit, shared across retries; it
  defaults to `--timeout`. Waiting for a concurrency slot and retry backoff do
  not consume this budget. Parent cancellation and deadlines still apply.
  For `wizcli`, execution includes image download, tar preparation, and scanning.
- `.concurrency` caps the number of work units running this step at once; it
  defaults to `1`. A work unit is one verification or scan task: one tag for
  `cosign`, one tag and platform for `wizcli`. The units of one tag can run in
  parallel when slots allow, and `--concurrency` should not be smaller than this
  value, because a tag waiting for a slot still holds a global one.
- `.retries` is the number of extra attempts after an infrastructure error, per
  work unit; it defaults to `0`. Policy denials are not retried.
- `.onDeny` is `block` (default) or `warn`, and applies to a policy denial. A
  denial blocks the tag; with `warn` the denial is recorded and the tag goes on
  to the next step and the copy.
- `.onError` is `block` (default) or `warn`, and applies to an exhausted
  infrastructure error (a timeout, a crashed tool, an unreachable registry). An
  error fails the tag; with `warn` the error is recorded and the tag goes on.
  The two are independent: `onError: warn` does not let a denial through, and
  `onDeny: warn` does not hide an error. With both set to `warn`, only a `skip`
  verdict can stop the tag.

A step with several units blocks on a denial with `onDeny: block`, otherwise
fails on an error with `onError: block`, otherwise skips if any unit skipped.
Warnings allow the pipeline to continue when none of those conditions apply.
The report retains the result of each unit.

A policy denial returns a `blocked` tag with `reason` set to the step name,
unless the step sets `onDeny: warn`. An `allow` verdict continues to the next
step. A provider may also return `skip`, which records a skipped tag and its
reason.

```yaml
artifacts:
  - source: ghcr.io/example/image
    destination: quay.io/mirror/image
    selector:
      semver: ">=1.0.0"
    hooks:
      pre:
        - name: signature
          provider: cosign
          cosign:
            signature:
              minAge: 12h
              matchOIDCIdentity:
                - issuer: https://token.actions.githubusercontent.com
                  subject: ^https://github\.com/example/image/.*$
            attestations:
              - type: slsa-provenance
                matchOIDCIdentity:
                  - issuer: https://token.actions.githubusercontent.com
                    subject: ^https://github\.com/slsa-framework/slsa-github-generator/.*$
            platform:
              platforms: [linux/amd64, linux/arm64]
              signature:
                matchOIDCIdentity:
                  - issuer: https://token.actions.githubusercontent.com
                    subject: ^https://github\.com/example/image/.*$
        - name: vuln-scan
          provider: wizcli
          timeout: 10m
          concurrency: 2
          retries: 1
          wizcli:
            platforms: [linux/amd64, linux/arm64]
            policies: [prod-vuln]
            publish: true
```

A key-based signature, such as a chart published with `cosign sign --key`
(a Helm chart is a single manifest, so no `platform` block is needed):

```yaml
artifacts:
  - source: public-registry.wiz.io/charts/wiz-sensor
    destination: quay.io/mirror/charts/wiz-sensor
    hooks:
      pre:
        - name: signature
          provider: cosign
          cosign:
            signature:
              publicKey: |
                -----BEGIN PUBLIC KEY-----
                MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAENQlf6X0DsdsOYZGCbV83JVKne7Kp
                3XwxwGj+rHJLUPTBAbXA+vL+eZcDiFkoGbrXMsHkYR5PW7xmClX3557D5A==
                -----END PUBLIC KEY-----
```

##### Wiz CLI scans

The `wizcli` provider scans container images with the
[Wiz CLI](https://docs.wiz.io), which flux-mirror runs as a subprocess. The
`wizcli` binary must be installed where flux-mirror runs; it is not part of the
flux-mirror image. A step fails to build, before any registry work, when the
binary or the credentials are missing.

- `.wizcli.platforms` is required: the platforms to scan, each `os/arch` or
  `os/arch/variant`, such as `linux/amd64`. Every platform is scanned on its own
  and the tag passes only when all of them pass. The copy still mirrors the whole
  index. A platform that is missing from a multi-arch source index is an error,
  never skipped.
- `.wizcli.policies` is an optional list of Wiz policy names. Without it,
  `wizcli` evaluates every policy of the account that applies to CLI scans.
- `.wizcli.binary` is the `wizcli` executable, `wizcli` on `PATH` by default.
- `.wizcli.publish` enables publishing scan results to the Wiz portal. It
  defaults to `false` (`--no-publish`); set it to `true` to publish.

Credentials are never part of the config. `wizcli` authenticates with the Wiz
service account in the `WIZ_CLIENT_ID` and `WIZ_CLIENT_SECRET` environment
variables, and both must be set. No Wiz project is passed, so the scan applies
to all projects associated with the service account. When publishing is enabled,
the report URL returned by Wiz is included in text output, verbose logs, and
structured reports if available.

`wizcli` cannot read an image from a registry without a Docker daemon, so for
each platform flux-mirror pulls the image at the digest resolved for the tag
into a temporary tarball, scans it, and removes it. Plan for the extra pull and
for temporary disk space (set `TMPDIR` to a volume with enough room) for
`concurrency` tarballs at a time. The scan runs against the pinned digest that
the copy then uses. Each platform scan is named with the source image and tag
(`source:tag`) instead of the temporary tarball path.

An exit code `0` with a successful report allows the tag, and exit code `4`
(`FAILED_BY_POLICY`) denies it, with the failed policy names in the report. Any
other exit code is a scan error. The provider fails closed: a failed verdict in
the report denies the tag even with exit code `0`, and a clean exit without a
usable successful report is an error rather than an allow. `wizcli` scans OCI
container images only. Scanning an OCI Helm chart as the source is not
supported: the chart is not extracted or scanned as a directory, and what the
step does with it is not defined. The destination type does not matter, because
the scan runs on the source before the copy.

### Charts

`.charts` is an optional field that lists Helm charts to mirror from an HTTP/S
Helm repository to an OCI registry (the default) or to a JFrog Artifactory Helm
repository. For each selected version, the chart `.tgz` is downloaded from the
source and either re-published to the destination as a Helm OCI artifact (a
config blob with the chart metadata and a layer with the tarball bytes) or, with
[`destinationType: artifactory`](#publishing-charts-to-a-helm-repository),
uploaded as a `.tgz` file. Charts use the same outcomes and overwrite/dry-run
semantics as artifacts; drift is detected by comparing the source tarball's
content digest against the destination chart-layer digest (OCI) or the stored
file's SHA-256 (Artifactory), so re-runs against an unchanged source are
idempotent.

Each entry offers the following subfields:

- `.name`, the chart name within the source repository. Required.
- `.source`, the HTTP/S Helm repository URL the chart is pulled from. Required.
  The scheme is optional and defaults to `https`; `http://` is accepted only with
  `--insecure`. The repository must serve a classic `index.yaml` plus chart
  tarballs. An `oci://` source is rejected: use [`.artifacts`](#artifacts).
- `.destination`, where the chart is published. Required. With the default
  `destinationType: oci` it is an OCI repository and the `oci://` prefix is
  optional (`ghcr.io/my-org/charts` and `oci://ghcr.io/my-org/charts` are the
  same); with `artifactory` it is a Helm repository directory URL.
- `.destinationType`, an optional kind of destination: `oci` (the default) or
  `artifactory`.
- `.selector`, required, which chart versions to mirror. It is the same
  [selector](#tag-selection) `.artifacts` use (`regex`, `semver`, `sortBy`,
  `limit`), applied to the version strings listed in the repository's
  `index.yaml`, for example `1.2.3+build.5` (not the OCI tag form
  `1.2.3_build.5`). Defaults are the same as for artifacts: sorted by `semver`,
  `limit: 1`, and **without `semver` no semver filter applies, so prereleases
  such as `1.2.0-rc.1` are included and, as the highest version, are picked
  first**. Set `semver: "*"` (or a range) to keep only releases, or a constraint
  with a prerelease suffix such as `">=1.0.0-0"` to include them explicitly.
- `.overwrite`, see [Overwrite and drift behavior](#overwrite-and-drift-behavior).
- `.ignoreDriftForExitCode`, see [Overwrite and drift behavior](#overwrite-and-drift-behavior).
- `.hooks.pre`, optional Helm provenance verification steps. Only the `helm`
  provider is supported for `charts[]`.

The `helm` provider downloads the chart's `.prov` sidecar from the chart package
URL plus `.prov`, then verifies its PGP signature and the archive digest using
the configured key. A missing `.prov`, invalid signature, or digest mismatch is
a policy denial handled by `onDeny`; network errors are handled by `onError`.
The key is an inline standard ASCII-armored public key; preserve the blank
separator between the armor headers and base64 body. Compact blocks without
that separator are rejected. Concatenate multiple public-key blocks to trust
more than one signer. A `.prov` sidecar is optional in the Helm repository
format, but required by this hook.

Helm repository authentication is **not** configured under `hosts`. It is loaded
automatically from the ambient Helm repositories config — Helm's default
`repositories.yaml`, or `$HELM_REPOSITORY_CONFIG` when set — so adding the
repository with `helm repo add` is enough for `flux mirror` to pick up matching
credentials. To mirror a chart that already lives in an OCI registry, list it
under [`.artifacts`](#artifacts) instead, where it is copied OCI-to-OCI as a
plain OCI artifact (authenticated through [`hosts`](#hosts)).

The chart `.name` is appended to `.destination` automatically: for `destination:
oci://quay.io/example/charts` and `name: nginx`, versions land at
`quay.io/example/charts/nginx:<version>`. Because OCI tags do not accept `+`,
semver build metadata (e.g. `1.2.3+meta`) is encoded with `_` in the destination
tag (`1.2.3_meta`); listing and comparison treat both forms as the same version.

```yaml
charts:
  - name: nginx
    source: https://charts.example.com
    destination: oci://quay.io/example/charts
    selector:
      semver: ">=15.0.0 <16.0.0"
      limit: 5
    hooks:
      pre:
        - name: verify-provenance
          provider: helm
          helm:
            publicKey: "<publisher's ASCII-armored PGP public key>"
```

#### Publishing charts to a Helm repository

With `destinationType: artifactory`, each selected chart version is uploaded as
`<name>-<version>.tgz` to a JFrog Artifactory Helm repository, which regenerates
its `index.yaml`. The destination rules are the same as for
[artifacts](#publishing-to-a-helm-repository): `.destination` is the repository
directory URL, the scheme is optional and defaults to `https`, and `http://` is
accepted only with `--insecure`. Authentication reuses [`hosts`](#hosts) for the
destination host (a credential without `username` is a bearer token, one with
`username` is Basic auth; cloud `provider` hosts are not supported and fail the
entry).

Unlike `oci`, the chart name is **not** appended to `.destination`: the file is
stored directly in the given directory, so add any chart directory yourself.

```yaml
hosts:
  - host: example.jfrog.io
    credential:
      value: ${JFROG_TOKEN}
charts:
  - name: aws-vpc-cni
    source: https://aws.github.io/eks-charts
    destination: example.jfrog.io/artifactory/helm-local/aws-vpc-cni
    destinationType: artifactory
    selector:
      semver: ">=1.20.0"
      limit: 3
```

Before a version is uploaded, the `Chart.yaml` inside the tarball must declare
the same `name` and `version` as the entry and the selected version; otherwise
only that version fails. Versions whose stored file is already identical, or that
drift without `overwrite`, are not inspected. A `403` from Artifactory usually
means the credential lacks deploy permission or the repository forbids
overwriting existing files.

### Hosts

`.hosts` is an optional field that configures per-host authentication for OCI
registry requests, covering both source pulls and destination pushes. A host
listed here takes priority over the ambient Docker config; requests to hosts that
are not listed fall back to the Docker config and its credential helpers
(`~/.docker/config.json`, or `$DOCKER_CONFIG` when set).

> **Note:** the `hosts` section does not apply to HTTP/S Helm repository
> *sources* (`.charts[].source`), which authenticate through the ambient Helm
> repositories config. It does apply to Artifactory Helm repository
> *destinations* (`destinationType: artifactory`).

Each entry has one required field, `.host`, the registry host (with optional
port) the entry applies to (e.g. `registry.example.com` or `localhost:5000`).
A host may appear more than once only when the entries are split by
[`.direction`](#host-direction); overlapping entries are rejected. Beyond that,
an entry configures a
[`.credential`](#per-host-credential) and/or a [`.tls`](#transport-tls) block, or
a [`.provider`](#cloud-registry-providers). A cloud `provider` is mutually
exclusive with `tls`, because a cloud registry is managed and its transport is
not customized; the default `generic` provider is an ordinary registry and
composes with both. A cloud `provider` may also carry a `credential`: its
identity is then exchanged for the cloud provider's registry credentials
instead of using the ambient cloud identity. On a cloud `provider` host the
credential must use `value`, `fromPath`, `jwkPath`, `jwkValue`, or
`provider: github|forgejo|spiffe`; `username`, `envelope`, and
`provider: gcp|azure|aws` are rejected — see
[Cloud registry providers](#cloud-registry-providers). The
[`dockerhub`](#docker-hub-oidc-provider) provider exchanges its required
`credential` identity for a Docker Hub access token instead; it rejects `tls`,
`ecr`, `acr`, and `gar`, accepts the same OIDC/JWT credential sources as a cloud
provider plus `credential.username` and `credential.expiration`, and reads the
connection ID from [`dockerhub`](#docker-hub-oidc-provider).
[`.maxChunkSize`](#blob-upload-chunking) tunes
blob uploads independently of auth. At least one of `credential`, a `provider`,
`tls`, or `maxChunkSize` must be set.

```yaml
hosts:
  # A per-host credential (HTTP-layer token).
  - host: registry.example.com
    credential:
      provider: github
  # A cloud registry provider, via ambient workload identity.
  - host: 123456789012.dkr.ecr.us-east-1.amazonaws.com
    provider: ecr
  # A cloud registry provider authenticated with a GitHub credential.
  - host: myregistry.azurecr.io
    provider: acr
    acr:
      tenantID: ${AZURE_TENANT_ID}
      clientID: ${AZURE_CLIENT_ID}
    credential:
      provider: github
      audiences:
        - api://AzureADTokenExchange
```

#### Host direction

`.hosts[].direction` limits an entry to one side of a mirror:

- `both` (default) applies the entry to source pulls and destination pushes.
- `source` applies it only to source pulls.
- `destination` applies it only to destination pushes.

This is what lets the same registry host carry different credentials for the
source and destination, for example when copying between two repositories on
`ghcr.io`.

```yaml
hosts:
  - host: ghcr.io
    direction: source
    credential:
      value: ${LEGACY_GHCR_TOKEN}
  - host: ghcr.io
    direction: destination
    credential:
      provider: github
```

#### Per-host credential

`.hosts[].credential` configures an HTTP-layer registry credential for the host.
`.type` is optional and selects the credential material. It defaults to `jwt`;
only `jwt` is supported today, with `x509` reserved for a future release.
Exactly one **token source** subfield selects how the credential is obtained:

- `.provider`, mints a fresh, per-request credential for the audiences using a
  cloud, CI, or SPIFFE identity, then caches and refreshes it on demand. One of
  `github`, `forgejo`, `gcp`, `azure`, `aws`, or `spiffe` — see
  [Credential providers](#credential-providers) for what each obtains and what the registry
  must accept.
- `.value`, sends the JSON Web Token configured inline as-is (e.g. a GitLab CI/CD `id_token`). Use `${VAR}` to substitute it from the environment while loading the config.
- `.fromPath`, sends the token read from the file at the path, with surrounding
  whitespace trimmed. On a `generic` host the file is re-read on every request,
  so the token can be rotated without restarting (useful for a projected
  ServiceAccount token); on a cloud `provider` host it is cached until near
  expiration.
- `.jwkPath`, signs a JWT with the private JSON Web Key in the file at the path.
  On a `generic` host a fresh JWT is signed per request; on a cloud `provider`
  host it is cached until near expiration. The key may be a bare JWK or a
  single-key JWK set (`{"keys":[...]}`), and its `kid` is carried in the JWT
  header. Generate a key pair with [`flux mirror keygen`](keygen.md).
- `.jwkValue`, signs a JWT with the private JSON Web Key configured inline, with
  the same per-request versus cached behavior as `.jwkPath`. Use `${VAR}` to
  substitute it from the environment while loading the config.

> **Cloud provider hosts:** `value`, `fromPath`, `jwkPath`, `jwkValue`, and
> `provider: github|forgejo|spiffe` are exchanged for the cloud registry
> credentials. `provider: gcp|azure|aws`, `username`, and `envelope` are rejected
> during config validation — see
> [Cloud registry providers](#cloud-registry-providers).

The signed and minted sources take additional claim subfields:

- `.issuer` and `.subject`, the issuer and subject claims. Both are **required**
  with `.jwkPath` or `.jwkValue`, and not allowed with the other sources.
- `.audiences`, the audience claim as a list. Allowed with `.jwkPath`,
  `.jwkValue`, or `.provider`, and defaults to the host. The audience pins the
  credential to a specific registry, so it must match what the registry (or the
  cloud identity provider) expects. On a cloud `provider` host, an unset
  `.audiences` uses the cloud provider's own default (`sts.amazonaws.com` for
  ECR, `api://AzureADTokenExchange` for ACR, and the workload identity provider's
  default audience for GAR) instead of the host. Every source accepts multiple
  values except the `gcp` and `azure` providers, which mint a token with a single
  `aud` and therefore reject a list longer than one.
- `.expiration`, the signed JWT lifetime, as a
  [duration](https://pkg.go.dev/time#ParseDuration). Allowed only with `.jwkPath`
  or `.jwkValue` — the sources whose lifetime `flux mirror` controls — and defaults
  to `60s`. A longer-lived token is cached and re-minted at half its lifetime.
  Every other source's lifetime is fixed by its issuer.

Two subfields apply to every token source:

- `.envelope`, an optional Go template applied to the resolved credential just
  before it is sent to the registry, for registries that expect the token in a
  specific serialized form. The template data is a single `.Token` field holding
  the credential, and two functions are available: `base64` (standard base64)
  and `hex` (lowercase hexadecimal). For example,
  `envelope: "token-{{ hex .Token }}"` sends the hex-encoded credential with a
  `token-` prefix. The envelope applies to both
  [transport styles](#bearer-token-vs-usernamepassword): it transforms the bearer
  token, or the password when `.credential.username` is set. An unset envelope
  sends the credential unchanged. It is only valid on a `generic` (or unset)
  `hosts[].provider`; it is rejected with a cloud `provider`.
- `.username`, controls how the resolved credential is transported, and therefore
  what the registry must accept — see
  [Bearer token vs. username/password](#bearer-token-vs-usernamepassword). It is
  only valid on a `generic` (or unset) `hosts[].provider`; it is rejected with a
  cloud `provider`.

##### Credential providers

When `.credential.provider` is set, the credential is obtained from the
provider's ambient identity for the audiences (defaulting to the host). This is
what the registry on the other side has to accept. On a cloud `provider` host,
only `github`, `forgejo`, and `spiffe` can be exchanged; `gcp`, `azure`, and
`aws` are rejected during config validation.

- `github` and `forgejo` request an OIDC ID token from the CI Actions OIDC
  endpoint (`ACTIONS_ID_TOKEN_REQUEST_URL` / `ACTIONS_ID_TOKEN_REQUEST_TOKEN`).
  The registry must trust the GitHub/Forgejo Actions issuer and match the token's
  audience and subject (e.g. `repo:my-org/my-repo:ref:refs/heads/main`). On a
  cloud `provider` host (`ecr`, `acr`, or `gar`), the same token is instead
  exchanged with the cloud provider for registry credentials, so the cloud
  identity provider must trust the GitHub/Forgejo Actions issuer. The two mint
  tokens the same way today but are kept distinct so each platform can diverge.
  Each audience is sent as a repeated `audience` query parameter; how the
  endpoint folds them into the token is up to the provider.
- `gcp` obtains a Google ID token for the audience via Application Default
  Credentials (the GKE/GCE metadata server, a service account key, or workload
  identity federation). The registry must trust Google's OIDC issuer and the
  configured audience. User credentials (`authorized_user`, e.g. from
  `gcloud auth application-default login`) cannot mint a token for a custom
  audience: with `.audiences` set the run fails, and with `.audiences` unset it
  falls back to the default-audience ID token carried in the ADC response, whose
  audience is the gcloud OAuth client ID and whose identity is the signed-in
  user.
- `azure` obtains a Microsoft Entra ID access token via the default Azure
  credential chain (AKS/managed identity, workload identity federation,
  environment credentials). The audience is requested as the `<aud>/.default`
  scope, so `.audiences` must contain a single application ID URI (or client ID)
  of a registered Entra application the registry validates tokens against.
- `aws` is not an OIDC token. AWS mints no JWT, so `flux mirror` signs an
  `sts:GetCallerIdentity` request with the ambient role credentials (IRSA, EC2
  instance role, environment, ...) and wraps it in a JWT-shaped envelope whose
  header is `{"alg":"none","typ":"aws-sigv4-getcalleridentity"}`. The audiences
  are carried as signed `X-Audience` header values, not as an OIDC audience
  claim: the registry accepts the request only if the signed list contains an
  identity it recognizes, so a single audience ties the request to that one
  registry while several authorize each registry listed. The registry verifies
  the caller by replaying the signed request to AWS STS and reading the returned
  account/ARN, so the destination **must** understand this scheme — a plain OIDC
  registry will not.
- `spiffe` fetches a JWT-SVID from the SPIFFE Workload API
  (`SPIFFE_ENDPOINT_SOCKET`) for the audiences and sends it as the credential.
  The extra audiences are carried as additional JWT-SVID audiences. The registry
  must trust the SPIFFE trust domain's JWT bundle. On a cloud provider host, the
  JWT-SVID is exchanged with the cloud provider, which must trust the SPIFFE
  trust domain. This is the HTTP-layer counterpart to the transport-layer SPIFFE
  X.509-SVID mTLS configured under [`.tls`](#transport-tls); the two are
  independent.

##### Resolving file paths

`.fromPath`, `.jwkPath`, and the `.tls.path` directory are resolved relative to
the config file's directory, and a config may only reference files under its own
directory tree. When the config is read from stdin (`-f -`), the process working
directory is used as the confinement root instead.

##### Bearer token vs. username/password

`.credential.username` controls how the resolved credential is
transported, and therefore what the registry on the other side must accept:

- **`credential.username` unset (default)** — the credential is treated as a **bearer
  token**. `sync` sends it as an HTTP Bearer credential on every request, with no
  auth challenge, and `login`/`secret` write it to the Docker config's
  `registrytoken` field. This suits registries that natively validate an OIDC
  token (or another self-contained bearer credential). `registrytoken` is
  understood by [go-containerregistry](https://github.com/google/go-containerregistry)
  (crane, and Flux's `OCIRepository`/`HelmRepository`), but **not** by `kubelet`
  image pulls. Because credential helpers only store username/secret pairs, a
  `registrytoken` is always written to the config file, never to a keychain
  helper.
- **`credential.username` set** — the credential becomes the **password** of a
  username/password pair. `sync` goes through the standard registry auth
  challenge (credentials are exchanged at the token endpoint, like the cloud
  providers), and `login`/`secret` write `username`/`password`/`auth`. Use this
  for registries such as Docker Hub, GHCR, and Quay, which expect a
  username/password login even when the username is a placeholder the registry
  ignores.

Choose `credential.username` deliberately: set it when the registry expects a
username/password login (or the credential will be consumed by `kubelet`), and
leave it unset when the registry validates a self-contained bearer token.

#### Cloud registry providers

`.hosts[].provider` selects how the host's registry credentials are obtained. It
defaults to `generic`, an ordinary registry for which `credential` and/or `tls`
configure the connection directly. The cloud values authenticate the host with a
cloud registry provider's workload identity — the same mechanism the
`flux push artifact` family uses — and obtain the registry's native credentials
directly. A cloud provider is mutually exclusive with `tls`; it composes with a
`credential`, whose identity is exchanged for the cloud provider's registry
credentials instead of using the ambient cloud identity. The `dockerhub` value
obtains credentials from a Docker Hub OIDC connection instead; see
[Docker Hub OIDC provider](#docker-hub-oidc-provider).

##### Credential combinations

A cloud `provider` accepts only an OIDC/JWT credential source, because the
credential is exchanged with the cloud provider. The allowed combinations are:

| `hosts[].credential` | With `hosts[].provider: ecr`, `acr`, or `gar` |
| --- | --- |
| unset | Allowed. Uses the ambient cloud identity. |
| `provider: github` or `forgejo` | Allowed. Exchanged via the CI Actions OIDC token. |
| `provider: spiffe` | Allowed. Exchanged as a JWT-SVID. |
| `value` | Allowed. Exchanged as an OIDC token. |
| `fromPath` | Allowed. Exchanged as an OIDC token. |
| `jwkPath` or `jwkValue` | Allowed with the required `issuer` and `subject`; optional `audiences` and `expiration`. The signed JWT is exchanged as an OIDC token. |
| `provider: gcp`, `azure`, or `aws` | Rejected. |
| `username` | Rejected; the cloud provider determines the registry username. |
| `envelope` | Rejected; the exchange requires the raw JWT. |
| any other combination | Rejected during config validation. |

`credential.type`, when set, must still be `jwt`. Tokens from `value`,
`fromPath`, `jwkPath`, and `jwkValue` must be JWTs with an `exp` claim. When
`audiences` is unset, the credential is minted for the cloud provider's
federation audience instead of the host: `sts.amazonaws.com` for ECR,
`api://AzureADTokenExchange` for ACR, and the workload identity provider's
default audience for GAR.

`flux-mirror` caches the resolved token for a cloud host and refreshes it when
it approaches expiration (80% of its lifetime, capped by
`--token-cache-max-duration`), so a `fromPath` file or JWK is not re-read or
re-signed on every request. Set `--token-cache-max-size 0` to disable the cache.

The supported `hosts[].provider` values are:

- `generic` (default), an ordinary registry whose authentication is configured
  through `credential` and/or `tls`. It is the implicit value when `provider` is
  omitted, and composes with both.
- `ecr`, for Amazon ECR. It uses the AWS credential chain (IRSA, EC2 instance
  role, environment, SSO), reading the region from the host. With a
  `credential`, the identity is exchanged via `AssumeRoleWithWebIdentity` (set
  `.audiences` to the role's expected audience, typically `sts.amazonaws.com`,
  and grant the role trust to the credential issuer).
- `acr`, for Azure ACR. It uses the default Azure credential chain (managed
  identity, workload identity, environment, ...). With a `credential`, the
  identity is exchanged as a client assertion, typically with the
  `api://AzureADTokenExchange` audience.
- `gar`, for Google GAR. It uses Google Application Default Credentials. With a
  `credential`, the identity is exchanged through Google Workload Identity
  Federation.
- `dockerhub`, for Docker Hub and Docker Hardened Images (`dhi.io`). It
  exchanges the host credential identity for a Docker Hub access token; see
  [Docker Hub OIDC provider](#docker-hub-oidc-provider).

When a cloud `provider` carries a `credential`, the matching `.ecr`, `.acr`, or
`.gar` block is required:

- `.ecr.roleARN` is the IAM role assumed with the credential identity via
  `AssumeRoleWithWebIdentity`. The region is derived from the ECR host, as in
  the rest of Flux. `.ecr.stsEndpoint` optionally overrides the STS endpoint.
- `.acr.tenantID` and `.acr.clientID` identify the Microsoft Entra application
  used as the client assertion.
- `.gar.workloadIdentityProvider` is the workload identity pool provider
  resource name; `.gar.gcpServiceAccount` optionally impersonates a service
  account. The built-in GKE workload identity pool only trusts GKE
  ServiceAccount tokens, so an external credential provider always needs an
  explicit `.gar` block.

```yaml
hosts:
  - host: 123456789012.dkr.ecr.us-east-1.amazonaws.com
    provider: ecr
    ecr:
      roleARN: arn:aws:iam::123456789012:role/flux-mirror
      # stsEndpoint: https://sts.us-east-1.amazonaws.com
    credential:
      provider: github
      audiences:
        - sts.amazonaws.com
  - host: myregistry.azurecr.io
    provider: acr
    acr:
      tenantID: ${AZURE_TENANT_ID}
      clientID: ${AZURE_CLIENT_ID}
    credential:
      provider: forgejo
  - host: us-docker.pkg.dev
    provider: gar
    gar:
      workloadIdentityProvider: projects/123/locations/global/workloadIdentityPools/gh/providers/gh
      # gcpServiceAccount: flux-mirror@my-project.iam.gserviceaccount.com
    credential:
      provider: github
```

The cloud providers' resolved credentials are presented to the registry as a
username/password pair through the standard registry auth challenge, and written
as `username`/`password`/`auth` by [`login`](login.md) and
[`secret`](secret.md).

#### Docker Hub OIDC provider

`provider: dockerhub` authenticates Docker Hub (`docker.io`,
`index.docker.io`, `registry-1.docker.io`), Docker Hub staging
(`registry-1-stage.docker.io`), and Docker Hardened Images (`dhi.io`) with a
[Docker Hub OIDC connection](https://docs.docker.com/accounts/security/oidc/).
It exchanges the identity configured in `credential` for a short-lived Docker Hub
access token, then presents that token as the password of the configured Docker
Hub username through the standard registry auth challenge.

`credential` is required and must select exactly one OIDC/JWT source, the same
way a cloud provider host does. The allowed combinations are:

| `hosts[].credential` | With `hosts[].provider: dockerhub` |
| --- | --- |
| unset | Rejected. The credential is required. |
| `provider: github` or `forgejo` | Allowed. Exchanged via the CI Actions OIDC token. |
| `provider: spiffe` | Allowed. Exchanged as a JWT-SVID. |
| `value` | Allowed. Exchanged as an OIDC token. |
| `fromPath` | Allowed. Exchanged as an OIDC token. |
| `jwkPath` or `jwkValue` | Allowed with the required `issuer` and `subject`; the signed JWT is exchanged as an OIDC token. |
| `provider: gcp`, `azure`, or `aws` | Rejected. |
| `username` | Required. The Docker Hub account the token is issued for. |
| `expiration` | Allowed with any source. The requested access token lifetime, `5m`–`6h`, default `1h`. |
| `audiences` | Rejected. The audience is fixed to the Docker Hub identity endpoint. |
| `envelope` | Rejected. The exchange requires the raw JWT. |
| any other combination | Rejected during config validation. |

`.credential.username` is required: it is the Docker Hub account the token is
issued for and is sent as the registry username. `.credential.expiration` is the
requested access token lifetime as a
[duration](https://pkg.go.dev/time#ParseDuration). It defaults to `1h` and must
be between `5m` and `6h`. Tokens are cached and refreshed when they approach
expiration. `tls`, `ecr`, `acr`, and `gar` are rejected. Tokens from `value`,
`fromPath`, `jwkPath`, and `jwkValue` must be JWTs with an `exp` claim.

Docker Hub OIDC connections currently accept only GitHub.com as the OIDC issuer,
so `provider: github` is the only source that works end to end today. The other
sources are accepted so the configuration does not change when Docker Hub
expands issuer support.

The connection ID lives in `.dockerhub.connectionID`, the connection UUID from
the Docker Hub organization settings. It is required.

The audience is fixed by the registry host: `https://identity.docker.com`, or
`https://identity-stage.docker.com` for `registry-1-stage.docker.io`. When using
the `github` or `forgejo` provider, the job must grant the `id-token: write`
permission.

```yaml
hosts:
  - host: docker.io
    provider: dockerhub
    dockerhub:
      connectionID: ${DOCKERHUB_OIDC_CONNECTIONID}
    credential:
      provider: github
      username: my-org
      # expiration: 1h
```

When a Docker Hub OIDC connection is also selected as the source, set
`direction: source` on one entry and `direction: destination` on another, as
with any other host.

#### Transport TLS

`.hosts[].tls` configures transport-layer TLS for the host's registry requests,
separately from the HTTP-layer `credential`. It is applied by `sync` (which
connects to the registry); `login` and `secret` do not open registry connections
and ignore it. It is not allowed on a cloud `provider` or `dockerhub` host.
Exactly one of the
following must be set:

- `.path`, a directory laid out like a mounted Flux `certSecretRef` Secret:
  - `ca.crt` supplies the CA bundle used to verify the registry's server
    certificate (one or more concatenated PEM certificates).
  - `tls.crt` and `tls.key` supply a client certificate and key for mTLS.

  At least one of `ca.crt` or the `tls.crt`/`tls.key` pair must be present, and
  the two files of the pair must be set together. Legacy Flux key names
  (`caFile`, `certFile`, `keyFile`) are accepted as fallbacks, with the standard
  names taking precedence. The directory is read with the same key names and
  validation as the Flux controllers; relative paths are resolved against the
  config file's directory and confined within it, exactly like the credential
  file paths.
- inline PEM values, set directly as `.ca.crt`, `.tls.crt`, and `.tls.key`.
  Use these when the PEM material is already available to the config, for
  example through `${VAR}` substitution, and cannot be mounted as a directory.
  `tls.crt` and `tls.key` must be set together, and at least one of `ca.crt` or
  the pair must be present.
- `.spiffe`, SPIFFE mutual TLS. `.spiffe.serverIDs` is required and lists the
  registry server identities to authorize. The client X.509-SVID and trust
  bundle come from the ambient Workload API socket (`SPIFFE_ENDPOINT_SOCKET`) and
  rotate automatically.

SPIFFE is always mutual TLS: when `.spiffe` is set, flux-mirror presents its own
X.509-SVID as the client certificate as part of the handshake. The independent
server/client halves of earlier revisions are gone, as is client-only SPIFFE.

Each `.spiffe.serverIDs` entry accepts the
[SPIFFE ID formats defined by Flux RFC-0014](/flux/integrations/spiffe-mtls/).

```yaml
hosts:
  # Custom CA for server verification and a static client cert for mTLS.
  - host: registry.example.com
    tls:
      path: ./certs # contains ca.crt, tls.crt, and tls.key

  # CA-only: verify the server with a custom CA, no client certificate.
  - host: ca-only.example.com
    tls:
      path: ./certs/ca-only # contains ca.crt

  # Inline PEM values, e.g. injected from CI secrets.
  - host: inline.example.com
    tls:
      ca.crt: ${REGISTRY_CA_PEM}
      tls.crt: ${REGISTRY_CLIENT_CERT_PEM}
      tls.key: ${REGISTRY_CLIENT_KEY_PEM}

  # SPIFFE mutual TLS: X.509-SVID client cert and SPIFFE server verification.
  - host: spiffe.example.com
    tls:
      spiffe:
        serverIDs:
          - spiffe://example.org/registry       # exact SPIFFE ID
          # - spiffe://example.org/registry/    # any ID under this prefix
          # - spiffe://example.org              # any SVID in this trust domain
          # - spiffe://self                     # any SVID in our own trust domain
```

#### Blob upload chunking

`.hosts[].maxChunkSize` is the maximum size, in KiB (1024 bytes), of a
blob-upload `PATCH` request to this host; larger blobs are split into chunked
uploads. It defaults to `0`, which disables chunking and sends one monolithic
`PATCH` per blob. Set it for registries or proxies that cap request body sizes.

## Working with Config

### Overwrite and drift behavior

`.artifacts[].overwrite` and `.charts[].overwrite` are optional fields that
control what happens when a tag or version already exists at the destination.
`flux mirror` does not overwrite by default, which keeps the safe path the
default on immutable registries (ECR with `IMMUTABLE` tag mutability, GAR with
tag immutability, Harbor with retention rules) and avoids redundant writes on
mutable ones.

When a tag already exists at the destination, the source and destination digests
are compared:

- **Same digest** — skipped silently.
- **Different digest, `overwrite: false`** — a warning is logged and the tag is
  left alone, reported as `drifted`. The mirror has diverged from source but is
  not brought back in sync without explicit consent.
- **Different digest, `overwrite: true`** — the new digest is pushed, replacing
  the destination tag. This fails if the destination registry enforces tag
  immutability.

The drift warning is useful even on immutable registries where the divergence
cannot be resolved automatically: it surfaces in the run output and the
[exit code](sync.md#exit-codes), which audit and alerting can hook
into. The [`--overwrite`](sync.md#flags) CLI flag forces `overwrite:
true` for every entry, overriding per-entry values, for one-off resyncs.

`.artifacts[].ignoreDriftForExitCode` and `.charts[].ignoreDriftForExitCode` are
optional booleans, `false` by default. When `true`, drifted tags (versions for
charts) for that entry are still logged and reported as `drifted`,
but they do not contribute to the drift exit code. If every drifted tag belongs
to an entry with `ignoreDriftForExitCode: true`, the run exits `0` and
`--drift-exit-code` is not applied. Use it for an entry whose destination is
expected to diverge, without muting drift for the rest of the config.

With `includeReferrers: true`, the same rule applies to referrers. Referrers
missing at the destination are always mirrored (there is nothing to overwrite) —
the common case when an upstream signature is published after the artifact was
first mirrored. Referrers that exist with a different digest are skipped
(default) or replaced (`overwrite: true`).

### Defaults

| Field                                | Default    |
|--------------------------------------|------------|
| `artifacts[].selector.sortBy`        | `semver`   |
| `artifacts[].selector.limit`         | `1`        |
| `artifacts[].overwrite`              | `false`    |
| `artifacts[].includeReferrers`       | `false`    |
| `artifacts[].ignoreDriftForExitCode` | `false`    |
| `artifacts[].destinationType`        | `oci`      |
| `artifacts[].verify`                 | unset      |
| `artifacts[].hooks`                  | unset      |
| `artifacts[].hooks.pre[].cosign.signature.minAge` | unset |
| `artifacts[].hooks.pre[].cosign.attestations` | unset |
| `artifacts[].hooks.pre[].cosign.platform.signature.minAge` | unset |
| `artifacts[].hooks.pre[].cosign.platform.attestations` | unset |
| `artifacts[].hooks.pre[].timeout`    | `--timeout` |
| `artifacts[].hooks.pre[].concurrency` | `1`       |
| `artifacts[].hooks.pre[].retries`    | `0`        |
| `artifacts[].hooks.pre[].onDeny`     | `block`    |
| `artifacts[].hooks.pre[].onError`    | `block`    |
| `artifacts[].hooks.pre[].wizcli.policies` | all CLI policies of the account |
| `artifacts[].hooks.pre[].wizcli.binary` | `wizcli` |
| `artifacts[].hooks.pre[].wizcli.publish` | `false` |
| `charts[].destinationType`           | `oci`      |
| `charts[].selector.sortBy`           | `semver`   |
| `charts[].selector.limit`            | `1`        |
| `charts[].overwrite`                 | `false`    |
| `charts[].ignoreDriftForExitCode`    | `false`    |
| `hosts[].direction`                  | `both`     |
| `hosts[].provider`                   | `generic`  |
| `hosts[].ecr`                        | unset      |
| `hosts[].acr`                        | unset      |
| `hosts[].gar`                        | unset      |
| `hosts[].credential.audiences`       | `host`     |
| `hosts[].credential.expiration`      | `60s`      |
| `hosts[].credential.envelope`        | unset      |
| `hosts[].maxChunkSize`               | `0`        |

A `limit` of `0` disables the cap and mirrors every matching tag or version. Use
it with care: unrestricted mirrors can consume significant bandwidth and storage
and may trip rate limits on upstream registries.
