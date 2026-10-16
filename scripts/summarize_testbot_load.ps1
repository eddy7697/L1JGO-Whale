param(
    [Parameter(Mandatory=$true)][string]$ResultsRoot,
    [string]$OutputFile = ''
)
$ErrorActionPreference='Stop'
Set-StrictMode -Version Latest
$rows = @(
    foreach ($directory in Get-ChildItem -LiteralPath $ResultsRoot -Directory) {
        $metadataPath = Join-Path $directory.FullName 'run.json'
        if (!(Test-Path -LiteralPath $metadataPath)) { continue } # Incomplete/failed runs have no PASS metadata.
        $meta = Get-Content -LiteralPath $metadataPath -Raw | ConvertFrom-Json
        if ($meta.PSObject.Properties.Name -contains 'diagnostic_only' -and $meta.diagnostic_only) {
            Write-Warning "Skipping diagnostic-only run $($directory.Name); not a capacity acceptance result."
            continue
        }
        $bot = Get-Content -LiteralPath (Join-Path $directory.FullName 'bot.json') -Raw | ConvertFrom-Json
        $assets = Get-Content -LiteralPath (Join-Path $directory.FullName 'assets.json') -Raw | ConvertFrom-Json
        if (!$bot.ok -or !$assets.passed) { throw "Invalid successful-run metadata in $($directory.Name)" }
        $samples = Get-Content -LiteralPath (Join-Path $directory.FullName 'server-process.json') -Raw | ConvertFrom-Json
        $start = [DateTimeOffset]::Parse($bot.measured_started_at)
        $end = [DateTimeOffset]::Parse($bot.finished_at)
        $window = @($samples | Where-Object { $at=[DateTimeOffset]::Parse($_.utc); $at -ge $start -and $at -le $end })
        if ($window.Count -lt 2) { throw "Insufficient CPU samples in $($directory.Name)" }
        $seconds = ([DateTimeOffset]::Parse($window[-1].utc)-[DateTimeOffset]::Parse($window[0].utc)).TotalSeconds
        $serverCPU = 100*($window[-1].cpu_seconds-$window[0].cpu_seconds)/$seconds
        $botCPU = 100*($window[-1].bot_cpu_seconds-$window[0].bot_cpu_seconds)/$seconds
        $peakWorking = ($window | Measure-Object working_set_bytes -Maximum).Maximum/1MB
        $peakPrivate = ($window | Measure-Object private_bytes -Maximum).Maximum/1MB
        foreach ($entry in $bot.ops.PSObject.Properties) {
            $op = $entry.Value
            if ($op.attempts -eq 0) { continue }
            [pscustomobject][ordered]@{
                run=$directory.Name;label=$meta.label;scenario=$meta.scenario;clients=$meta.clients;slots=$meta.slots
                operation=$entry.Name;success=$op.success;errors=$op.errors;timeouts=$op.timeouts
                warmup_errors=$op.warmup.errors;warmup_timeouts=$op.warmup.timeouts
                throughput_per_s=$op.throughput_per_s;p50_ms=$op.latency.p50_ms;p95_ms=$op.latency.p95_ms;p99_ms=$op.latency.p99_ms;max_ms=$op.latency.max_ms
                measured_s=$bot.measured_s;cpu_sample_s=$seconds;server_cpu_percent_one_core=$serverCPU;bot_cpu_percent_one_core=$botCPU
                peak_working_set_mib=$peakWorking;peak_private_mib=$peakPrivate;assets_passed=$assets.passed
                server_sha256=$meta.server_sha256;bot_sha256=$meta.bot_sha256
            }
        }
    }
)
if ($OutputFile) { $rows | ConvertTo-Json -Depth 5 | Set-Content -LiteralPath $OutputFile -Encoding UTF8 }
else { $rows }
