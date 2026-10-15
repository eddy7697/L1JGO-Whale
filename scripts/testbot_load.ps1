param(
    [Parameter(Mandatory=$true)][string]$ServerExe,
    [string]$BotExe = '',
    [ValidateRange(2,512)][int]$Clients = 12,
    [ValidateRange(2,100)][int]$Slots = 32,
    [ValidateSet('move','trade','warehouse','mixed')][string]$Scenario = 'mixed',
    [ValidateRange(5,3600)][int]$DurationSeconds = 60,
    [ValidateRange(0,600)][int]$WarmupSeconds = 10,
    [ValidateRange(1,60)][int]$OpTimeoutSeconds = 5,
    [ValidateRange(0,10000)][int]$MoveIntervalMilliseconds = 200,
    [string]$Label = 'candidate',
    [string]$OutputRoot = ''
)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$taskRepo = Split-Path $PSScriptRoot -Parent
if ($Clients % 2 -ne 0) { throw 'Clients must be even.' }
if ($Label -notmatch '^[a-zA-Z0-9_-]+$') { throw 'Label must contain letters, digits, underscores or hyphens.' }
$ServerExe = (Resolve-Path -LiteralPath $ServerExe).Path
if (!$BotExe) { $BotExe = Join-Path $taskRepo 'bin/testbot.exe' }
$BotExe = (Resolve-Path -LiteralPath $BotExe).Path
$fixtureExe = Join-Path $taskRepo 'bin/loadfixture.exe'
if (!(Test-Path -LiteralPath $fixtureExe)) { throw 'Build cmd/loadfixture into bin/loadfixture.exe first.' }
if (!$OutputRoot) { $OutputRoot = Join-Path $taskRepo 'bin/load-results' }
$taskID = [Guid]::NewGuid().ToString('N').Substring(0,12)
$taskRun = Join-Path $OutputRoot "$Label-$Scenario-$Clients-$taskID"
New-Item -ItemType Directory -Path $taskRun -Force | Out-Null
$taskRun = (Resolve-Path -LiteralPath $taskRun).Path
$taskRuntime = Join-Path $taskRun 'runtime'
$taskContainer = "codex-load-$taskID"
$taskDB = "l1jload_$taskID"
$taskPassword = [Guid]::NewGuid().ToString('N')
$created = $false
$serverProcess = $null
$botProcess = $null
$oldDSN = $env:L1JGO_LOAD_DSN
$oldConfig = $env:L1JGO_CONFIG
$oldPassword = $env:TESTBOT_PASSWORD
$oldBotPassword = $env:L1JGO_BOT_PASSWORD
$taskPGEnvironment = @{}
foreach ($entry in Get-ChildItem Env: | Where-Object { $_.Name -like 'PG*' }) { $taskPGEnvironment[$entry.Name]=$entry.Value }

function Assert-Exit([string]$Operation) {
    if ($LASTEXITCODE -ne 0) { throw "$Operation failed (exit $LASTEXITCODE)." }
}
function Copy-FixtureTree([string]$Source, [string]$Destination) {
    New-Item -ItemType Directory -Path $Destination -Force | Out-Null
    foreach ($entry in Get-ChildItem -LiteralPath $Source) {
        $target = Join-Path $Destination $entry.Name
        if ($entry.PSIsContainer) { Copy-FixtureTree $entry.FullName $target }
        elseif (!(Test-Path -LiteralPath $target)) { Copy-Item -LiteralPath $entry.FullName -Destination $target }
    }
}
try {
    # Child processes must not inherit an unrelated PostgreSQL service, host or database.
    foreach ($name in $taskPGEnvironment.Keys) { Remove-Item -LiteralPath "Env:$name" }
    & docker run --detach --rm --name $taskContainer --publish '127.0.0.1::5432' --env POSTGRES_USER=fixture --env "POSTGRES_PASSWORD=$taskPassword" --env "POSTGRES_DB=$taskDB" postgres:15-alpine | Out-Null
    Assert-Exit 'Start disposable PostgreSQL'; $created = $true
    $ready = $false
    for ($attempt=0; $attempt -lt 60; $attempt++) {
        & docker exec $taskContainer pg_isready -U fixture -d $taskDB 2>&1 | Out-Null
        if ($LASTEXITCODE -eq 0) { $ready=$true; break }
        Start-Sleep -Milliseconds 500
    }
    if (!$ready) { throw 'Disposable PostgreSQL did not become ready.' }
    $portOutput = @(& docker port $taskContainer '5432/tcp')
    Assert-Exit 'Read PostgreSQL loopback port'
    $mapping = $portOutput[0].Trim()
    if ($mapping -notmatch '^127\.0\.0\.1:(\d+)$') { throw 'PostgreSQL is not bound exclusively to loopback.' }
    $dbPort = $Matches[1]
    $env:L1JGO_LOAD_DSN = "postgres://fixture:${taskPassword}@127.0.0.1:${dbPort}/${taskDB}?sslmode=disable"
    $env:TESTBOT_PASSWORD = $taskPassword
    $env:L1JGO_BOT_PASSWORD = $taskPassword
    & $fixtureExe -mode seed -clients $Clients -slots $Slots -runtime $taskRuntime
    Assert-Exit 'Seed isolated fixture'
    foreach ($directory in @('data/yaml','data/xml','data/dialogs','scripts')) {
        Copy-FixtureTree (Join-Path $taskRepo $directory) (Join-Path $taskRuntime $directory)
    }
    # Reserve an ephemeral loopback port; startup below fails if another process wins the race.
    $listener = New-Object System.Net.Sockets.TcpListener([System.Net.IPAddress]::Loopback,0)
    $listener.Start(); $gamePort = $listener.LocalEndpoint.Port; $listener.Stop()
    $config = Get-Content -LiteralPath (Join-Path $taskRepo 'config/server.toml') -Raw
    $config = $config -replace '(?m)^dsn = .*$', ('dsn = "' + $env:L1JGO_LOAD_DSN + '"')
    $config = $config -replace '(?m)^bind_address = .*$', "bind_address = `"127.0.0.1:$gamePort`""
    $config = $config -replace '(?m)^max_online_users = .*$', 'max_online_users = 1024'
    $config = $config -replace '(?m)^auto_create_accounts = .*$', 'auto_create_accounts = false'
    $config = $config -replace '(?m)^level = "debug".*$', 'level = "warn"'
    $env:L1JGO_CONFIG = Join-Path $taskRuntime 'server.toml'
    [IO.File]::WriteAllText($env:L1JGO_CONFIG,$config,(New-Object Text.UTF8Encoding($false)))
    & $fixtureExe -mode check-config -runtime $taskRuntime -clients $Clients
    Assert-Exit 'Validate actual isolated server configuration'
    $serverProcess = Start-Process -FilePath $ServerExe -WorkingDirectory $taskRuntime -WindowStyle Hidden -PassThru -RedirectStandardOutput (Join-Path $taskRun 'server.stdout.log') -RedirectStandardError (Join-Path $taskRun 'server.stderr.log')
    $ready=$false
    for ($attempt=0; $attempt -lt 120; $attempt++) {
        $serverProcess.Refresh()
        if ($serverProcess.HasExited) { throw 'Server exited during startup. Inspect server logs.' }
        $probe = New-Object Net.Sockets.TcpClient
        try { $probe.Connect('127.0.0.1',$gamePort); $ready=$true } catch {} finally { $probe.Dispose() }
        if ($ready) { break }; Start-Sleep -Milliseconds 500
    }
    if (!$ready) { throw 'Server did not listen within 60 seconds.' }
    $reportPath = Join-Path $taskRun 'bot.json'
    $botArgs = @('-load','-addr',"127.0.0.1:$gamePort",'-clients',$Clients,'-duration',"${DurationSeconds}s",'-warmup',"${WarmupSeconds}s",'-op-timeout',"${OpTimeoutSeconds}s",'-move-interval',"${MoveIntervalMilliseconds}ms",'-scenario',$Scenario,'-account-prefix','load','-json',('"'+$reportPath+'"'))
    $botProcess = Start-Process -FilePath $BotExe -ArgumentList $botArgs -WorkingDirectory $taskRuntime -WindowStyle Hidden -PassThru -RedirectStandardOutput (Join-Path $taskRun 'bot.stdout.log') -RedirectStandardError (Join-Path $taskRun 'bot.stderr.log')
    # Windows PowerShell 5.1 needs the native handle retained to report ExitCode after polling.
    $null = $botProcess.Handle
    $samples = New-Object 'System.Collections.Generic.List[object]'
    $deadline = [DateTime]::UtcNow.AddSeconds($DurationSeconds+$WarmupSeconds+$Clients*4+90)
    while (!$botProcess.HasExited) {
        $serverProcess.Refresh()
        if ($serverProcess.HasExited) { throw 'Server exited during load.' }
        $samples.Add([pscustomobject]@{utc=[DateTime]::UtcNow.ToString('o');cpu_seconds=$serverProcess.TotalProcessorTime.TotalSeconds;working_set_bytes=$serverProcess.WorkingSet64;private_bytes=$serverProcess.PrivateMemorySize64;bot_cpu_seconds=$botProcess.TotalProcessorTime.TotalSeconds;bot_working_set_bytes=$botProcess.WorkingSet64})
        if ([DateTime]::UtcNow -gt $deadline) { throw 'Bot exceeded bounded runtime.' }
        Start-Sleep -Milliseconds 1000; $botProcess.Refresh()
    }
    $botProcess.WaitForExit()
    $samples | ConvertTo-Json -Depth 4 | Set-Content -LiteralPath (Join-Path $taskRun 'server-process.json') -Encoding UTF8
    if ($botProcess.ExitCode -ne 0) { throw "Bot failed (exit $($botProcess.ExitCode)); inspect logs in $taskRun" }
    $report = Get-Content -LiteralPath $reportPath -Raw | ConvertFrom-Json
    if (!$report.ok) { throw 'Bot reported unsuccessful workload.' }
    $requiredOps = switch ($Scenario) {
        'move' { @('move') }
        'trade' { @('trade') }
        'warehouse' { @('warehouse_deposit','warehouse_withdraw','warehouse_cycle') }
        'mixed' { @('move','trade','warehouse_deposit','warehouse_withdraw','warehouse_cycle') }
    }
    foreach ($name in $requiredOps) {
        $op = $report.ops.$name
        if ($op.attempts -le 0 -or $op.success -le 0 -or $op.errors -ne 0 -or $op.timeouts -ne 0 -or $op.warmup.errors -ne 0 -or $op.warmup.timeouts -ne 0) {
            throw "Operation $name did not complete cleanly; inspect bot.json."
        }
    }
    # Real disconnects must finish saving before the asset check. Never patch DB balances to pass.
    $verified=$false
    for ($attempt=0;$attempt -lt 30;$attempt++) {
        $serverProcess.Refresh()
        if ($serverProcess.HasExited) { throw 'Server exited while waiting for logout persistence; inspect server.stderr.log.' }
        # PS 5.1 turns redirected native stderr into a terminating error under Stop.
        # A pending logout is expected here; preserve the exit code and bounded retry.
        $savedErrorPreference=$ErrorActionPreference
        try {
            $ErrorActionPreference='Continue'
            $verifyOutput = @(& $fixtureExe -mode verify -clients $Clients -slots $Slots -withdrawals $report.totals.total_warehouse_withdrawals 2>&1)
            $verifyExit=$LASTEXITCODE
        } finally { $ErrorActionPreference=$savedErrorPreference }
        if ($verifyExit -eq 0) { $verification=$verifyOutput; $verified=$true; break }
        $verifyOutput | Out-String | Set-Content -LiteralPath (Join-Path $taskRun 'verify.stderr.log') -Encoding UTF8
        Start-Sleep -Milliseconds 1000
    }
    if (!$verified) { throw 'Asset conservation / logout verification failed.' }
    $serverProcess.Refresh()
    if ($serverProcess.HasExited) { throw 'Server exited before post-load verification completed.' }
    $verification | Set-Content -LiteralPath (Join-Path $taskRun 'assets.json') -Encoding UTF8
    [ordered]@{label=$Label;scenario=$Scenario;clients=$Clients;slots=$Slots;duration_seconds=$DurationSeconds;warmup_seconds=$WarmupSeconds;op_timeout_seconds=$OpTimeoutSeconds;move_interval_ms=$MoveIntervalMilliseconds;server_sha256=(Get-FileHash -LiteralPath $ServerExe -Algorithm SHA256).Hash;bot_sha256=(Get-FileHash -LiteralPath $BotExe -Algorithm SHA256).Hash;fixture_sha256=(Get-FileHash -LiteralPath $fixtureExe -Algorithm SHA256).Hash;logical_cpus=[Environment]::ProcessorCount;postgres_image='postgres:15-alpine';completed_utc=[DateTime]::UtcNow.ToString('o')} | ConvertTo-Json | Set-Content -LiteralPath (Join-Path $taskRun 'run.json') -Encoding UTF8
    Write-Output "PASS $taskRun"
}
finally {
    # Only handles created above are stopped; the normal server is never selected by name.
    if ($null -ne $botProcess) { $botProcess.Refresh(); if (!$botProcess.HasExited) { Stop-Process -Id $botProcess.Id -Force } }
    if ($null -ne $serverProcess) { $serverProcess.Refresh(); if (!$serverProcess.HasExited) { Stop-Process -Id $serverProcess.Id -Force } }
    if ($created) { & docker rm --force --volumes $taskContainer 2>&1 | Out-Null }
    $env:L1JGO_LOAD_DSN=$oldDSN; $env:L1JGO_CONFIG=$oldConfig; $env:TESTBOT_PASSWORD=$oldPassword
    $env:L1JGO_BOT_PASSWORD=$oldBotPassword
    foreach ($name in $taskPGEnvironment.Keys) { Set-Item -LiteralPath "Env:$name" -Value $taskPGEnvironment[$name] }
    # Credentials belong only to the deleted disposable DB. Remove the generated config as well.
    $privateConfig = Join-Path $taskRuntime 'server.toml'
    if (Test-Path -LiteralPath $privateConfig) { Remove-Item -LiteralPath $privateConfig }
}
