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

& $ApiFlow check

Pop-Location
```

The consumer repository can keep contracts, profiles, and scenarios together. Build `apiflow-local.exe` again after changing the engine.

## Exercise third-party-core locally

```powershell
$ApiFlow = "$env:TEMP\apiflow-local.exe"
Push-Location C:\path\to\spb-eu-api-tests

$env:THIRD_PARTY_CORE_API_HOST = "recex-bapi.spb.eu"
$env:THIRD_PARTY_CORE_CLIENT_ID = "<client-id>"
$env:THIRD_PARTY_CORE_CLIENT_SECRET = "<client-secret>"
$env:THIRD_PARTY_CORE_CALLER_CLIENT_ID = "<10-digit-random-caller-client-id>"
$env:THIRD_PARTY_CORE_TEST_DATE = (Get-Date).ToString("yyyy-MM-dd")

& $ApiFlow test third-party-core
```

Run only one scenario while iterating:

```powershell
& $ApiFlow test third-party-core --scenario 001-subscriptionLifecycle
```

Secrets must stay in the local shell or a secret manager, never in YAML.
