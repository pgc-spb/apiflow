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

.\scripts\apiflow-local.ps1 check -ApiFlow $ApiFlow

Pop-Location
```

The consumer repository can keep contracts, profiles, and scenarios together. Build `apiflow-local.exe` again after changing the engine.

## Exercise third-party-core locally

```powershell
$ApiFlow = "$env:TEMP\apiflow-local.exe"
Push-Location C:\path\to\spb-eu-api-tests

Copy-Item .apiflow.local.env.example .apiflow.local.env
# Fill .apiflow.local.env with the shared local OAuth credentials.
.\scripts\apiflow-local.ps1 test -ApiFlow $ApiFlow
```

Run only one scenario while iterating:

```powershell
.\scripts\apiflow-local.ps1 test -Scenario 001-subscriptionLifecycle -ApiFlow $ApiFlow
```

Fetch and cache a token without printing it:

```powershell
.\scripts\apiflow-local.ps1 token
```

`.apiflow.local.env` and `.local/` are ignored. Never commit them.
