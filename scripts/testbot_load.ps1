param(
    [Parameter(Mandatory=$true)][string]$ServerExe,
    [string]$BotExe = '',
    [ValidateRange(2,1000)][int]$Clients = 12,
    [ValidateRange(2,100)][int]$Slots = 32,
    [ValidateSet('move','trade','warehouse','mixed','world')][string]$Scenario = 'mixed',
    [ValidateSet('spread','hotspot')][string]$WorldLayout = 'spread',
    [ValidateRange(5,7200)][int]$DurationSeconds = 60,
    [ValidateRange(0,600)][int]$WarmupSeconds = 10,
    [ValidateRange(1,60)][int]$OpTimeoutSeconds = 5,
    [ValidateRange(0,10000)][int]$MoveIntervalMilliseconds = 200,
    [ValidateRange(200,100000)][int]$MaxEvents = 10000,
    [string]$Label = 'candidate',
    [string]$OutputRoot = '',
    [ValidateRange(0,7200)][int]$CPUProfileSeconds = 0,
    [ValidateRange(0,7200)][int]$CPUProfileDelaySeconds = 60,
    [switch]$WorldTerrain,
    [switch]$BindWorldNpcs,
    [switch]$GodotProfile,
    [switch]$StrictGodot,
    [string]$GodotProject = '',
    [string]$GodotExe = 'Godot_v4.7.2-stable_win64_console.exe',
    [switch]$StartupOnly
)
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
$taskRepo = Split-Path $PSScriptRoot -Parent
if ($WorldTerrain -and $Scenario -ne 'world') { throw 'WorldTerrain requires Scenario world.' }
if ($BindWorldNpcs -and $Scenario -ne 'world') { throw 'BindWorldNpcs requires Scenario world.' }
if ($StrictGodot -and !$GodotProject) { throw 'StrictGodot requires GodotProject.' }
if ($GodotProject) {
    if ($Scenario -ne 'move' -or $StartupOnly -or $CPUProfileSeconds) { throw 'Use -Scenario move for a separate Godot smoke run.' }
    if ($Clients -ne 2) { throw 'Godot session probes require exactly two fixture accounts.' }
    $GodotProject = (Resolve-Path -LiteralPath $GodotProject).Path
    $GodotExe = (Get-Command -Name $GodotExe -CommandType Application -ErrorAction Stop).Source
}
if ($Clients % 2 -ne 0) { throw 'Clients must be even.' }
if ($CPUProfileSeconds -gt 0 -and ($StartupOnly -or ($CPUProfileDelaySeconds+$CPUProfileSeconds -gt $WarmupSeconds+$DurationSeconds))) {
    throw 'CPU profile requires a load run long enough to finish both delay and capture.'
}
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
$dbStatsProcess = $null
$oldDSN = $env:L1JGO_LOAD_DSN
$oldConfig = $env:L1JGO_CONFIG
$oldPassword = $env:TESTBOT_PASSWORD
$oldBotPassword = $env:L1JGO_BOT_PASSWORD
$oldDiagnostics = $env:L1JGO_LOOP_DIAGNOSTICS
$taskProfileEnvironment = @{}
foreach ($name in @('L1JGO_CPU_PROFILE','L1JGO_CPU_PROFILE_DELAY','L1JGO_CPU_PROFILE_DURATION','L1JGO_SPAWN_DIAGNOSTICS','L1J_GODOT_BUFF_ICON_PACKET','L1J_GODOT_ITEM_DESC_NO_GFX_FALLBACK','L1J_GODOT_SKILL_DELAY_PACKET','L1J_GODOT_SHOP_BLESS_PREFIX')) {
    $taskProfileEnvironment[$name] = [Environment]::GetEnvironmentVariable($name)
    [Environment]::SetEnvironmentVariable($name,$null)
}
$samples = New-Object 'System.Collections.Generic.List[object]'
$runOK = $false
$godotDifferences = @()
$failure = ''
$runStarted = [DateTime]::UtcNow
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
        & docker exec $taskContainer pg_isready -h 127.0.0.1 -U fixture -d $taskDB 2>&1 | Out-Null
        if ($LASTEXITCODE -eq 0) { $ready=$true; break }
        Start-Sleep -Milliseconds 500
    }
    if (!$ready) { throw 'Disposable PostgreSQL did not become ready.' }
    $portOutput = @(& docker port $taskContainer '5432/tcp')
    Assert-Exit 'Read PostgreSQL loopback port'
    $mapping = $portOutput[0].Trim()
    if ($mapping -notmatch '^127\.0\.0\.1:(\d+)$') { throw 'PostgreSQL is not bound exclusively to loopback.' }
    $dbPort = $Matches[1]
    $dbStatsProcess = Start-Process -FilePath 'docker' -ArgumentList @('stats','--no-trunc','--format','"{{json .}}"',$taskContainer) -WindowStyle Hidden -PassThru -RedirectStandardOutput (Join-Path $taskRun 'db-stats.jsonl') -RedirectStandardError (Join-Path $taskRun 'db-stats.stderr.log')
    $env:L1JGO_LOAD_DSN = "postgres://fixture:${taskPassword}@127.0.0.1:${dbPort}/${taskDB}?sslmode=disable"
    $env:TESTBOT_PASSWORD = if ($GodotProject) { [Guid]::NewGuid().ToString('N').Substring(0,12) } else { $taskPassword }
    $env:L1JGO_BOT_PASSWORD = $taskPassword
    $worldArgs = @()
    if ($Scenario -eq 'world') { $worldArgs = @('-world-layout',$WorldLayout,'-source',$taskRepo) }
    & $fixtureExe -mode seed -clients $Clients -slots $Slots -runtime $taskRuntime @worldArgs
    Assert-Exit 'Seed isolated fixture'
    if ($GodotProject) {
        & docker exec $taskContainer psql -U fixture -d $taskDB -v ON_ERROR_STOP=1 -c "UPDATE characters SET class_type=3, class_id=734, exp=55810962, known_spells='[1,3,13]' WHERE id IN (10000,10001)"
        Assert-Exit 'Prepare two Godot probe characters'
    }
    foreach ($directory in @('data/yaml','data/xml','data/dialogs','scripts')) {
        Copy-FixtureTree (Join-Path $taskRepo $directory) (Join-Path $taskRuntime $directory)
    }
    if ($Scenario -eq 'world') {
        Copy-Item -LiteralPath (Join-Path $taskRuntime 'world-manifest.json') -Destination (Join-Path $taskRun 'world-manifest.json')
        Copy-Item -LiteralPath (Join-Path $taskRuntime 'world-topology.json') -Destination (Join-Path $taskRun 'world-topology.json')
    }
    if ($WorldTerrain) {
        $terrainManifest = Get-Content -LiteralPath (Join-Path $taskRuntime 'world-manifest.json') -Raw | ConvertFrom-Json
        $terrainMaps = @(foreach ($actor in $terrainManifest.actors) {
            $actor.map_id
            if ($actor.PSObject.Properties.Name -contains 'teleport_to' -and $null -ne $actor.teleport_to) { $actor.teleport_to.map_id }
        }) | Sort-Object -Unique
        $terrainFiles = @('data/yaml/map_list.yaml') + @($terrainMaps | ForEach-Object { "map/$_.txt" })
        $terrainEvidence = @($terrainFiles | ForEach-Object {
            $terrainPath = Join-Path $taskRuntime $_
            if (!(Test-Path -LiteralPath $terrainPath -PathType Leaf)) { throw "Missing world terrain file: $_" }
            [pscustomobject]@{path=$_;sha256=(Get-FileHash -LiteralPath $terrainPath -Algorithm SHA256).Hash}
        })
        [ordered]@{enabled=$true;map_ids=@($terrainMaps);files=$terrainEvidence} | ConvertTo-Json -Depth 5 | Set-Content -LiteralPath (Join-Path $taskRun 'world-terrain.json') -Encoding UTF8
    }
    # Reserve an ephemeral loopback port; startup below fails if another process wins the race.
    $listener = New-Object System.Net.Sockets.TcpListener([System.Net.IPAddress]::Loopback,0)
    $listener.Start(); $gamePort = $listener.LocalEndpoint.Port; $listener.Stop()
    $template = if ($GodotProject -or $GodotProfile) { 'config/server.godot.toml' } else { 'config/server.toml' }
    $config = Get-Content -LiteralPath (Join-Path $taskRepo $template) -Raw
    if ($config -match '(?m)^\s*eddy_(dir|env_file)\s*=') { throw 'Isolated runs require a self-contained TOML with no local Eddy overrides.' }
    $config = $config -replace '(?m)^dsn = .*$', ('dsn = "' + $env:L1JGO_LOAD_DSN + '"')
    $config = $config -replace '(?m)^bind_address = .*$', "bind_address = `"127.0.0.1:$gamePort`""
    $config = $config -replace '(?m)^max_online_users = .*$', 'max_online_users = 1024'
    $config = $config -replace '(?m)^auto_create_accounts = .*$', 'auto_create_accounts = false'
    $config = $config -replace '(?m)^level = "(?:debug|info)".*$', 'level = "warn"'
    $env:L1JGO_CONFIG = Join-Path $taskRuntime 'server.toml'
    [IO.File]::WriteAllText($env:L1JGO_CONFIG,$config,(New-Object Text.UTF8Encoding($false)))
    $publicConfig = $config -replace '(?m)^dsn = .*$', 'dsn = "<disposable-loopback-database>"'
    [IO.File]::WriteAllText((Join-Path $taskRun 'server-config.redacted.toml'),$publicConfig,(New-Object Text.UTF8Encoding($false)))
    & $fixtureExe -mode check-config -runtime $taskRuntime -clients $Clients
    Assert-Exit 'Validate actual isolated server configuration'
    $env:L1JGO_LOOP_DIAGNOSTICS = Join-Path $taskRun 'loop.jsonl'
    if ($CPUProfileSeconds -gt 0) {
        $env:L1JGO_CPU_PROFILE = Join-Path $taskRun 'server-cpu.pprof'
        $env:L1JGO_CPU_PROFILE_DELAY = "${CPUProfileDelaySeconds}s"
        $env:L1JGO_CPU_PROFILE_DURATION = "${CPUProfileSeconds}s"
    }
    if ($BindWorldNpcs) { $env:L1JGO_SPAWN_DIAGNOSTICS = Join-Path $taskRun 'spawn-npcs.json' }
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
    $worldManifestPath = Join-Path $taskRuntime 'world-manifest.json'
    if ($BindWorldNpcs) {
        $spawnSnapshot = Join-Path $taskRun 'spawn-npcs.json'
        $snapshotReady = $false
        for ($attempt=0; $attempt -lt 120; $attempt++) {
            $serverProcess.Refresh()
            if ($serverProcess.HasExited) { throw 'Server exited before NPC spawn evidence completed.' }
            if (Test-Path -LiteralPath $spawnSnapshot -PathType Leaf) {
                try {
                    $spawnData = Get-Content -LiteralPath $spawnSnapshot -Raw | ConvertFrom-Json
                    if ($spawnData.schema -eq 1) { $snapshotReady=$true; break }
                } catch { }
            }
            Start-Sleep -Milliseconds 500
        }
        if (!$snapshotReady) { throw 'Missing complete NPC spawn evidence; use a server with startup diagnostics support.' }
        & $fixtureExe -mode bind-world-npcs -clients $Clients -slots $Slots -runtime $taskRuntime -source $taskRepo -spawn-snapshot $spawnSnapshot
        Assert-Exit 'Bind exact runtime NPC identities'
        $worldManifestPath = Join-Path $taskRuntime 'world-manifest.bound.json'
        Copy-Item -LiteralPath $worldManifestPath -Destination (Join-Path $taskRun 'world-manifest.bound.json')
    }
    if ($GodotProject) {
        # Allow logout persistence to complete before reusing either fixture account.
        $checks = @(
            @{tool='smoke_login_380'; account='load000'; expect=@('PASS: in world as id 10000 on map 4',"inventory: $Slots entries",'vitals: hp 1000/1000 mp 100/100')},
            @{tool='godot_session_probe'; account='load000'; expect=@('PASS: inventory contents and order after relog','PASS: party rejection and acceptance','PASS: local, party and whisper chat')},
            @{tool='smoke_skill_delay_380'; account='load001'; expect=@('PASS: server reported the shared skill delay','reported total 500 ms','PASS: a 10 ms skill casts again')}
        )
        foreach ($check in $checks) {
            $tool = $check.tool
            $log = Join-Path $taskRun "$tool.log"
            $probeScript = if ($tool -eq 'godot_session_probe') { Join-Path $PSScriptRoot "$tool.gd" } else { "tools/$tool.gd" }
            Start-Sleep -Milliseconds 750
            & $GodotExe --headless --path $GodotProject --log-file (Join-Path $taskRun "$tool.engine.log") -s $probeScript -- --slots $Slots --port $gamePort --account $check.account --password $env:TESTBOT_PASSWORD 2>&1 | Tee-Object -FilePath $log
            Assert-Exit $tool
            $result = Get-Content -LiteralPath $log -Raw
            foreach ($expected in $check.expect) {
                if (!$result.Contains($expected)) { throw "$tool did not report $expected" }
            }
            if ($result -match '(?m)^DIFF:') { $godotDifferences += $tool }
            if ($result -match '(?m)^(FAIL|SKIP):') { throw "$tool skipped or failed" }
        }
        if ($godotDifferences.Count) {
            Write-Output "GODOT_DIFF $taskRun"
            if ($StrictGodot) { throw "Godot differs from Eddy in $($godotDifferences -join ', ')" }
        } else {
            Write-Output "GODOT_SMOKE_PASS $taskRun"
        }
        $runOK=$true
        return
    }
    if ($StartupOnly) {
        for ($i=0;$i -lt 15;$i++) {
            $serverProcess.Refresh()
            if ($serverProcess.HasExited) { throw 'Server failed during world startup smoke.' }
            $samples.Add([pscustomobject]@{utc=[DateTime]::UtcNow.ToString('o');cpu_seconds=$serverProcess.TotalProcessorTime.TotalSeconds;working_set_bytes=$serverProcess.WorkingSet64;private_bytes=$serverProcess.PrivateMemorySize64})
            Start-Sleep -Seconds 1
        }
        $runOK=$true
        Write-Output "STARTUP_ONLY_PASS $taskRun (no player capacity claim)"
        return
    }
    $reportPath = Join-Path $taskRun 'bot.json'
    $botArgs = @('-load','-addr',"127.0.0.1:$gamePort",'-clients',$Clients,'-duration',"${DurationSeconds}s",'-warmup',"${WarmupSeconds}s",'-op-timeout',"${OpTimeoutSeconds}s",'-move-interval',"${MoveIntervalMilliseconds}ms",'-scenario',$Scenario,'-account-prefix','load','-max-events',$MaxEvents,'-json',('"'+$reportPath+'"'))
    if ($Scenario -eq 'world') { $botArgs += @('-world-manifest',('"'+$worldManifestPath+'"')) }
    if ($WorldTerrain) { $botArgs += @('-world-map-root',('"'+$taskRuntime+'"')) }
    $botProcess = Start-Process -FilePath $BotExe -ArgumentList $botArgs -WorkingDirectory $taskRuntime -WindowStyle Hidden -PassThru -RedirectStandardOutput (Join-Path $taskRun 'bot.stdout.log') -RedirectStandardError (Join-Path $taskRun 'bot.stderr.log')
    # Windows PowerShell 5.1 needs the native handle retained to report ExitCode after polling.
    $null = $botProcess.Handle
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
    $workloadFailure = ''
    if ($botProcess.ExitCode -ne 0) { $workloadFailure = "Bot failed (exit $($botProcess.ExitCode))" }
    $report = Get-Content -LiteralPath $reportPath -Raw | ConvertFrom-Json
    if (!$report.ok) { $workloadFailure = 'Bot reported unsuccessful workload.' }
    if ($Scenario -eq 'world') {
        if (!($report.PSObject.Properties.Name -contains 'capacity_pass') -or !$report.capacity_pass) {
            $workloadFailure = 'World capacity is failed or incomplete; inspect capacity_reasons and operation samples.'
        }
    }
    $requiredOps = switch ($Scenario) {
        'move' { @('move') }
        'trade' { @('trade') }
        'warehouse' { @('warehouse_deposit','warehouse_withdraw','warehouse_cycle') }
        'mixed' { @('move','trade','warehouse_deposit','warehouse_withdraw','warehouse_cycle') }
        'world' { @() } # world runner reports coverage and per-operation thresholds.
    }
    foreach ($name in $requiredOps) {
        $op = $report.ops.$name
        if ($op.attempts -le 0 -or $op.success -le 0 -or $op.errors -ne 0 -or $op.timeouts -ne 0 -or $op.warmup.errors -ne 0 -or $op.warmup.timeouts -ne 0) {
            $workloadFailure = "Operation $name did not complete cleanly; inspect bot.json."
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
            if ($Scenario -eq 'world') {
                $verifyOutput = @(& $fixtureExe -mode verify -clients $Clients -slots $Slots -report $reportPath -runtime $taskRuntime @worldArgs 2>&1)
            } else {
                $verifyOutput = @(& $fixtureExe -mode verify -clients $Clients -slots $Slots -withdrawals $report.totals.total_warehouse_withdrawals 2>&1)
            }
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
    if ($CPUProfileSeconds -gt 0) {
        $profilePath = Join-Path $taskRun 'server-cpu.pprof'
        if (!(Test-Path -LiteralPath $profilePath -PathType Leaf) -or (Get-Item -LiteralPath $profilePath).Length -eq 0) {
            throw 'Requested CPU profile is missing or empty; diagnostic capture failed.'
        }
    }
    if ($workloadFailure) { throw $workloadFailure }
    if ($CPUProfileSeconds -gt 0) { Write-Output "DIAGNOSTIC_COMPLETE $taskRun (CPU profile; no capacity acceptance)" }
    else { Write-Output "PASS $taskRun" }
    $runOK = $true
}
catch {
    $failure = $_.Exception.Message
    Write-Output "FAIL $taskRun : $failure"
    throw
}
finally {
    # Persist failure evidence too; a crashed workload must never disappear from the matrix.
    $samples | ConvertTo-Json -Depth 4 | Set-Content -LiteralPath (Join-Path $taskRun 'server-process.json') -Encoding UTF8
    [ordered]@{ok=$runOK;startup_only=[bool]$StartupOnly;strict_godot=[bool]$StrictGodot;godot_differences=$godotDifferences;godot_smoke=[bool]$GodotProject;godot_profile=[bool]($GodotProject -or $GodotProfile);diagnostic_only=($CPUProfileSeconds -gt 0 -or [bool]$GodotProject);cpu_profile_seconds=$CPUProfileSeconds;cpu_profile_delay_seconds=$CPUProfileDelaySeconds;failure=$failure;label=$Label;scenario=$Scenario;layout=$WorldLayout;clients=$Clients;slots=$Slots;duration_seconds=$DurationSeconds;warmup_seconds=$WarmupSeconds;op_timeout_seconds=$OpTimeoutSeconds;move_interval_ms=$MoveIntervalMilliseconds;max_events=$MaxEvents;world_terrain=[bool]$WorldTerrain;bind_world_npcs=[bool]$BindWorldNpcs;server_sha256=(Get-FileHash -LiteralPath $ServerExe -Algorithm SHA256).Hash;bot_sha256=(Get-FileHash -LiteralPath $BotExe -Algorithm SHA256).Hash;fixture_sha256=(Get-FileHash -LiteralPath $fixtureExe -Algorithm SHA256).Hash;logical_cpus=[Environment]::ProcessorCount;postgres_image='postgres:15-alpine';started_utc=$runStarted.ToString('o');completed_utc=[DateTime]::UtcNow.ToString('o')} | ConvertTo-Json | Set-Content -LiteralPath (Join-Path $taskRun 'run.json') -Encoding UTF8
    # Only handles created above are stopped; the normal server is never selected by name.
    if ($null -ne $botProcess) { $botProcess.Refresh(); if (!$botProcess.HasExited) { Stop-Process -Id $botProcess.Id -Force } }
    if ($null -ne $dbStatsProcess) { $dbStatsProcess.Refresh(); if (!$dbStatsProcess.HasExited) { Stop-Process -Id $dbStatsProcess.Id -Force } }
    if ($created) {
        # Preserve test-only asset state even for failed runs before deleting the DB.
        # The dump contains no account password fields or connection credentials.
        $savedErrorPreference=$ErrorActionPreference
        try {
            $ErrorActionPreference='Continue'
            & docker exec $taskContainer psql -U fixture -d $taskDB -c "COPY (SELECT 'inventory' AS location,char_id AS owner,item_id,count::bigint,obj_id FROM character_items UNION ALL SELECT 'warehouse',c.id,w.item_id,w.count::bigint,w.item_obj_id FROM warehouse_items w LEFT JOIN characters c ON c.account_name=w.account_name AND c.name=w.char_name) TO STDOUT WITH CSV HEADER" 2> (Join-Path $taskRun 'db-assets.stderr.log') | Set-Content -LiteralPath (Join-Path $taskRun 'db-assets.csv') -Encoding UTF8
            # Capture only PostgreSQL checkpoint system lines after measurement.
            # Exclude statements, account fields and connection credentials.
            & docker logs $taskContainer 2>&1 | ForEach-Object { [string]$_ } | Where-Object { $_ -match '\bLOG:\s+checkpoint (starting|complete):' } | Set-Content -LiteralPath (Join-Path $taskRun 'postgres-checkpoints.log') -Encoding UTF8
            # Keep the exact stored flags too: aggregate quantities cannot explain an equipped-state mismatch.
            & docker exec $taskContainer psql -U fixture -d $taskDB -c "COPY (SELECT char_id,obj_id,item_id,count,bless,identified,equipped,equip_slot,enchant_lvl FROM character_items ORDER BY char_id,obj_id) TO STDOUT WITH CSV HEADER" 2> (Join-Path $taskRun 'db-inventory-state.stderr.log') | Set-Content -LiteralPath (Join-Path $taskRun 'db-inventory-state.csv') -Encoding UTF8
            & docker exec $taskContainer psql -U fixture -d $taskDB -c "COPY (SELECT id,name,level,exp,hp,mp,max_hp,max_mp,x,y,map_id,heading,food,online_status FROM characters ORDER BY id) TO STDOUT WITH CSV HEADER" 2> (Join-Path $taskRun 'db-characters.stderr.log') | Set-Content -LiteralPath (Join-Path $taskRun 'db-characters.csv') -Encoding UTF8
        } finally { $ErrorActionPreference=$savedErrorPreference }
    }
    if ($null -ne $serverProcess) { $serverProcess.Refresh(); if (!$serverProcess.HasExited) { Stop-Process -Id $serverProcess.Id -Force } }
    if ($created) { & docker rm --force --volumes $taskContainer 2>&1 | Out-Null }
    $env:L1JGO_LOAD_DSN=$oldDSN; $env:L1JGO_CONFIG=$oldConfig; $env:TESTBOT_PASSWORD=$oldPassword
    $env:L1JGO_BOT_PASSWORD=$oldBotPassword
    $env:L1JGO_LOOP_DIAGNOSTICS=$oldDiagnostics
    foreach ($name in $taskProfileEnvironment.Keys) { [Environment]::SetEnvironmentVariable($name,$taskProfileEnvironment[$name]) }
    foreach ($name in $taskPGEnvironment.Keys) { Set-Item -LiteralPath "Env:$name" -Value $taskPGEnvironment[$name] }
    # Credentials belong only to the deleted disposable DB. Remove the generated config as well.
    $privateConfig = Join-Path $taskRuntime 'server.toml'
    if (Test-Path -LiteralPath $privateConfig) { Remove-Item -LiteralPath $privateConfig }
}
