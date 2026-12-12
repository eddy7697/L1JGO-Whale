param([ValidateSet('fixture','persistence','login')][string]$Suite='fixture')
# Validate only in a fresh loopback test database.
$ErrorActionPreference = 'Stop'
$taskContainer = 'codex-world-fixture-' + [guid]::NewGuid().ToString('N').Substring(0,12)
$taskPassword = [guid]::NewGuid().ToString('N')
$taskDB = 'l1jload_' + [guid]::NewGuid().ToString('N').Substring(0,12)
$oldLoadDSN = $env:L1JGO_LOAD_DSN
$oldLoginDSN = $env:L1JGO_TEST_LOGIN_DSN
$taskPGEnvironment = @{}
foreach ($entry in Get-ChildItem Env: | Where-Object { $_.Name -like 'PG*' }) { $taskPGEnvironment[$entry.Name]=$entry.Value }
$taskCreated = $false
try {
    foreach ($name in $taskPGEnvironment.Keys) { Remove-Item -LiteralPath "Env:$name" }
    & docker run --detach --rm --name $taskContainer --publish '127.0.0.1::5432' --env POSTGRES_USER=fixture --env "POSTGRES_PASSWORD=$taskPassword" --env "POSTGRES_DB=$taskDB" postgres:15-alpine | Out-Null
    if ($LASTEXITCODE -ne 0) { throw 'Disposable database failed to start.' }
    $taskCreated=$true
    $ready=$false
    for ($i=0;$i -lt 60;$i++) {
        & docker exec $taskContainer pg_isready -h 127.0.0.1 -U fixture -d $taskDB *> $null
        if ($LASTEXITCODE -eq 0) { $ready=$true;break }
        Start-Sleep -Milliseconds 500
    }
    if (!$ready) { throw 'Disposable database not ready.' }
    $portOutput = @(& docker port $taskContainer '5432/tcp')
    if ($LASTEXITCODE -ne 0 -or $portOutput[0].Trim() -notmatch '^127\.0\.0\.1:(\d+)$') { throw 'Invalid loopback binding.' }
    $taskPort=$Matches[1]
    $env:L1JGO_LOAD_DSN="postgres://fixture:${taskPassword}@127.0.0.1:${taskPort}/${taskDB}?sslmode=disable"
    Push-Location (Split-Path -Parent $PSScriptRoot)
    try {
        if ($Suite -eq 'login') {
            $env:L1JGO_TEST_LOGIN_DSN = $env:L1JGO_LOAD_DSN
            go test ./internal/system -run '^TestLoginPostgres(Assets|Lifecycle)$' -count=1 -timeout 5m -v
        } elseif ($Suite -eq 'persistence') {
            go test ./internal/system -run '^TestAutoSavePostgres$' -count=1 -timeout 5m -v
        } else {
            go test ./cmd/loadfixture -run '^TestWorldFixturePostgres$' -count=1 -timeout 5m -v
        }
        if ($LASTEXITCODE -ne 0) { throw 'World fixture database validation failed.' }
    } finally { Pop-Location }
} finally {
    $env:L1JGO_LOAD_DSN=$oldLoadDSN
    $env:L1JGO_TEST_LOGIN_DSN=$oldLoginDSN
    foreach ($name in $taskPGEnvironment.Keys) { Set-Item -LiteralPath "Env:$name" -Value $taskPGEnvironment[$name] }
    if ($taskCreated) { & docker rm --force --volumes $taskContainer | Out-Null }
}
