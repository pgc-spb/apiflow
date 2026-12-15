# APIFlow

APIFlow is a Go CLI for manually controlled, OpenAPI-aware HTTP workflows. Scenarios define ordered requests, captures, assertions, and cleanup in YAML; the OpenAPI document supplies the current operation and response-status contract.

The project starts as a small, dependency-light core around:

- OAuth2 client credentials with bearer-token caching;
- strict YAML profiles and scenarios;
- OpenAPI 3.x indexing and JSON Schema validation through `libopenapi`;
- Swagger 2.0 normalization through `kin-openapi` before shared validation;
- request parameters/body and response status/header/body contract checks;
- generated path/query/header/cookie parameter fixtures;
- generated validator-proven invalid body and parameter fixtures;
- response captures and interpolation;
- explicit reverse-order cleanup policies;
- bounded, redacted HTTP execution and JSON/JUnit reports.

SPB-specific endpoints, credentials, business fixtures, and live scenarios belong in a separate consumer repository.

## Manual Contract Overrides

This is APIFlow's out-of-jail feature: OpenAPI drives validation by default, but the test author keeps final control when the published contract is wrong.

A scenario can declare a narrow, step-local correction for one exact response path:

```yaml
contract:
  response:
    overrides:
      - path: $.insuree.address.line2
        types: [string, "null"]
        reason: The API returns null when the second address line is absent
```

This means: validate the response normally, but accept `null` at `$.insuree.address.line2` for this step because the source contract says only `string` and the live API proves otherwise.

The escape hatch is deliberately controlled:

- it affects one step and one JSON path only;
- every allowed runtime type must be listed explicitly;
- a human-readable reason is mandatory;
- undeclared paths and types still fail;
- status, headers, operation matching, request schemas, and the rest of the response schema still validate;
- applied overrides are recorded in JSON and JUnit reports;
- the source OpenAPI document is never modified.

This lets tests continue to expose real implementation behavior while preserving evidence of the contract defect until the specification or service is fixed.

For a confirmed live status that is absent from OpenAPI, a step can allow that status explicitly:

```yaml
contract:
  response:
    status_codes: [400]
    status_reason: The live API returns 400 for a duplicate resource
expect:
  status: 400
```

Response bodies can be checked with JSONPath assertions:

```yaml
expect:
  status: 400
  body:
    jsonpath:
      $.detail:
        contains: "duplicate"
```

Supported JSONPath assertions are `equals`, `contains`, `matches`, `exists`, and `is_null`. The assertion path is limited to dot-separated JSON object and array indexes in this release.

An identifier that may be absent on an unsuccessful response can be captured optionally:

```yaml
capture_optional:
  resource_id: subscriptionId
```

Cleanup steps can depend on an optional capture:

```yaml
cleanup:
  - name: delete-created-resource
    when_capture: resource_id
    request:
      method: DELETE
      path: /resources/${captures.resource_id}
    expect:
      status: 204
```

This makes cleanup conditional and avoids attempting a request after a resource identifier was never returned.

## Releases

Every successful push to `main` creates the next patch `vMAJOR.MINOR.PATCH`
tag. The first tag is `v0.1.0`. Consumer repositories resolve the newest
available `v*.*.*` tag instead of pinning a commit SHA.

## Status

Project commands:

```text
apiflow check
apiflow test <project> [--env <environment>]
apiflow sync <project> [--env <environment>] --check
```

Low-level commands remain available when debugging a single file:

```text
apiflow validate --profile <path>
apiflow inspect  --profile <path>
apiflow run      --profile <path> --scenario <path>
apiflow sync     --profile <path> --output <path> [--check]
```

`check` is offline. `test` discovers scenarios for the selected profile and writes reports below `artifacts/<project>/<environment>/`.

## Install

```powershell
go install github.com/pgc-spb/apiflow/cmd/apiflow@latest
apiflow version
```

## Project configuration

Create `apiflow.yaml` at the consumer repository root:

```yaml
version: 1
artifacts: artifacts
projects:
  orders:
    profiles: apiflow/orders/profile.yaml
    scenarios: apiflow/orders/*.scenario.yaml
    fixtures: apiflow/generated/orders.yaml
```

Then run:

```powershell
$env:ORDERS_CLIENT_ID = "target-api-client-id"
$env:ORDERS_CLIENT_SECRET = "target-api-client-secret"

apiflow check
apiflow test orders
apiflow sync orders --check
```

Projects can point `profiles` at one default `profile.yaml`, or at a path containing `{env}` for multiple environments. `--env` is required only with an `{env}` profile path. Scenarios can be discovered from either a directory or a file glob. They are then selected by their declared `profile`, so API-owned files can be kept together in one directory while scenarios remain distinguishable by filename. Use `NNN-camelCase.scenario.yaml`: three digits followed by one camelCase word. JSON and JUnit report names are derived from each scenario filename.

When neither source is declared, a profile uses the colocated `openapi.json`.
Use `api.openapi_url` for a remote contract or `api.openapi_file` to override the
conventional filename. File paths are resolved relative to the profile.

Secrets must be supplied through environment variables or a GitHub Environment. Never commit a profile containing a literal client secret.

## Profile

```yaml
name: rec
api:
  base_url: https://api.example.test/v1
  openapi_url: https://api.example.test/v1/api-docs
auth:
  type: oauth2-client-credentials
  token_url: https://identity.example.test/token
  client_id: ${ORDERS_CLIENT_ID}
  client_secret: ${ORDERS_CLIENT_SECRET}
  scopes:
    - api:read
  refresh_skew: 1m
http:
  request_timeout: 15s
  response_body_limit: 4194304
cleanup:
  default: always
```

Profiles reject unknown YAML fields and unset environment references before network execution. APIFlow has no SaaS account and needs no APIFlow-specific credentials. Credential variable names are chosen by each API profile, so separate APIs can use separate secrets.

## Scenario

```yaml
name: resource-workflow
profile: rec
requires_cleanup: true
steps:
  - name: create
    operation_id: createResource
    request:
      method: POST
      path: /resources
      body: '{"name":"integration-test"}'
    expect:
      status: 201
    capture:
      resource_id: response.id
  - name: read
    operation_id: getResource
    request:
      method: GET
      path: /resources/${captures.resource_id}
    expect:
      status: 200
cleanup:
  - name: delete
    operation_id: deleteResource
    request:
      method: DELETE
      path: /resources/${captures.resource_id}
    expect:
      status: 204
```

Cleanup runs in reverse declaration order. Policies are:

- `never`: skip cleanup and warn/report retained resources in the future report format;
- `on-success`: clean only after all workflow steps pass;
- `always`: attempt cleanup after success or failure.

A scenario with `requires_cleanup: true` fails before network execution when the selected policy is `never` or no cleanup steps are declared.

## Security

- Token endpoint response bodies are never included in errors.
- Runner errors omit authorization details and raw network response bodies.
- The HTTP runner overrides caller-provided `Authorization` headers with its current bearer token.
- Response bodies are size-limited before being returned.
- Rotate credentials immediately if they have appeared in conversation logs, local unignored files, or Git history.

## Development

```powershell
go test ./...
go test -race ./...
go vet ./...
go build ./cmd/apiflow
```

The implementation is developed test-first. Network behavior is exercised against `httptest.Server`; unit and pull-request tests do not require an external API.

## Generated Fixtures

`sync` fetches the current authenticated OpenAPI document and generates managed YAML format version 2 for operations with request bodies or parameters. Path-level parameters are inherited and operation-level parameters override them by `(in, name)`.

Each request media type and parameter receives a schema-valid value plus `minimum` and `maximum` boundary values. Invalid fixtures cover missing required fields, enum violations, regex mismatches, string/array lengths, numeric bounds, and the closest deterministic boundary-negative cases. Every invalid case is retained only when the OpenAPI schema validator proves it invalid. Generation supports nested references, required properties, enums, patterns, formats, numeric/string/array bounds, examples, defaults, and OAS 3.1 exclusive bounds.

The generated file is deterministic and can be committed in a private consumer repository. `sync --check` compares bytes without modifying the file and exits nonzero when it is missing or stale. Scenario YAML remains human-owned and is never rewritten.

## Reports

`run` can emit structured JSON with `--json-report <path>` and JUnit XML with `--junit-report <path>`. Reports include the scenario, profile, executed and cleanup steps, capture keys, OpenAPI source, and source SHA-256. They intentionally omit capture values, authorization data, tokens, request bodies, and response bodies.

## Current limitations

- OpenAPI 3.x validation covers operation matching plus request/response parameters, schemas, and status/media types. Swagger 2.0 is normalized in memory before the same checks.
- Captures support dotted object paths and numeric array indices.
- The runner executes sequentially; parallel suites and rate limiting are not implemented.
- Fixture generation rejects recursive required graphs and schema combinations for which a deterministic valid value cannot be proven.
- Generated fixtures cover schema constraints available through request bodies and path/query/header/cookie parameters; complex parameter serialization styles are not yet rendered as concrete URLs.
- OpenAPI schema conversion reports the normalized OpenAPI version and retains the source version for diagnostics.
