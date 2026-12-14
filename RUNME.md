# Local development

From the APIFlow repository root:

```powershell
go test ./...
go vet ./...
go build -o "$env:TEMP\apiflow-local.exe" ./cmd/apiflow
```

## Check a consumer repository

```powershell
$ApiFlow = "$env:TEMP\apiflow-local.exe"
Push-Location C:\path\to\spb-eu-api-tests

$env:THIRD_PARTY_CORE_OPENAPI_URL = "http://127.0.0.1:8765/openapi.json"
& $ApiFlow check

Pop-Location
```

The consumer repository can keep contracts, profiles, and scenarios together. Build `apiflow-local.exe` again after changing the engine.

## Exercise third-party-core locally

In the consumer repository, start the pinned contract server:

```powershell
python -m http.server 8765 --bind 127.0.0.1 --directory apiflow/third-party-core
```

In another PowerShell terminal:

```powershell
$ApiFlow = "$env:TEMP\apiflow-local.exe"
Push-Location C:\path\to\spb-eu-api-tests

$env:THIRD_PARTY_CORE_API_HOST = "recex-bapi.spb.eu"
$env:THIRD_PARTY_CORE_OPENAPI_URL = "http://127.0.0.1:8765/openapi.json"
$env:THIRD_PARTY_CORE_CLIENT_ID = "<client-id>"
$env:THIRD_PARTY_CORE_CLIENT_SECRET = "<client-secret>"
$env:THIRD_PARTY_CORE_CALLER_CLIENT_ID = "<10-digit-random-caller-client-id>"
$env:THIRD_PARTY_CORE_TEST_DATE = (Get-Date).ToString("yyyy-MM-dd")

& $ApiFlow test third-party-core --env pp
```

Run only one scenario while iterating:

```powershell
& $ApiFlow test third-party-core --env pp --scenario get-subscription-pp.scenario
```

Secrets must stay in the local shell or a secret manager, never in YAML.
