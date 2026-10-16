param(
    [Parameter(Mandatory=$true)][string]$ResultsRoot,
    [string]$OutputFile = ''
)
$ErrorActionPreference='Stop'
Set-StrictMode -Version Latest
function Read-OptionalJson([string]$Path) {
    if (Test-Path -LiteralPath $Path) { Get-Content -LiteralPath $Path -Raw | ConvertFrom-Json }
}
function To-Instant($Value) {
    if ($Value -is [DateTimeOffset]) { return $Value }
    if ($Value -is [DateTime]) { return [DateTimeOffset]$Value }
    return [DateTimeOffset]::Parse($Value,[Globalization.CultureInfo]::InvariantCulture)
}
function Prop($Object,[string]$Name,$Default=$null) {
    if ($null -ne $Object -and $Object.PSObject.Properties.Name -contains $Name) { return $Object.$Name }
    return $Default
}
$rows=@(foreach ($directory in Get-ChildItem -LiteralPath $ResultsRoot -Directory) {
    $meta=Read-OptionalJson (Join-Path $directory.FullName 'run.json')
    if ($null -eq $meta -or $meta.scenario -ne 'world') { continue }
    $bot=Read-OptionalJson (Join-Path $directory.FullName 'bot.json')
    $assets=Read-OptionalJson (Join-Path $directory.FullName 'assets.json')
    $row=[ordered]@{run=$directory.Name; label=$meta.label; clients=$meta.clients; layout=$meta.layout; harness_ok=$meta.ok; startup_only=$meta.startup_only; failure=$meta.failure; server_sha256=$meta.server_sha256; bot_sha256=$meta.bot_sha256; fixture_sha256=$meta.fixture_sha256; diagnostic_only=(Prop $meta 'diagnostic_only' $false); capacity_status=(Prop $bot 'capacity_status' 'not_run'); capacity_reasons=(Prop $bot 'capacity_reasons' @()); assets_passed=(Prop $assets 'passed' $false)}
    if ($row.diagnostic_only) { $row.capacity_status='diagnostic_only' }
    if ($null -eq $bot) { [pscustomobject]$row; continue }
    if ([string]::IsNullOrWhiteSpace([string](Prop $bot 'measured_started_at' '')) -or [string]::IsNullOrWhiteSpace([string](Prop $bot 'finished_at' ''))) {
        $row['measurement_started']=$false
        $row['measured_s']=(Prop $bot 'measured_s' 0)
        $row['workload_failure']=(Prop $bot 'failure' '')
        [pscustomobject]$row
        continue
    }
    $row['measurement_started']=$true
    $start=(To-Instant $bot.measured_started_at)
    $end=(To-Instant $bot.finished_at)
    $row['measured_s']=$bot.measured_s
    $row['ops']=$bot.ops
    $row['schedule']=$bot.schedule
    $row['totals']=$bot.totals
    $samples=Read-OptionalJson (Join-Path $directory.FullName 'server-process.json')
    $window=@($samples | Where-Object { $at=(To-Instant $_.utc); $at -ge $start -and $at -le $end })
    if ($window.Count -ge 2) {
        $seconds=((To-Instant $window[-1].utc)-(To-Instant $window[0].utc)).TotalSeconds
        $row['resources']=[ordered]@{
            sample_s=$seconds
            server_cpu_percent_one_core=100*($window[-1].cpu_seconds-$window[0].cpu_seconds)/$seconds
            bot_cpu_percent_one_core=100*($window[-1].bot_cpu_seconds-$window[0].bot_cpu_seconds)/$seconds
            server_peak_working_mib=($window | Measure-Object working_set_bytes -Maximum).Maximum/1MB
            server_peak_private_mib=($window | Measure-Object private_bytes -Maximum).Maximum/1MB
            bot_peak_working_mib=($window | Measure-Object bot_working_set_bytes -Maximum).Maximum/1MB
        }
    }
    # Per-second summaries cannot be merged into exact p95/p99. Aggregate only
    # exact counts/sums/maxima; client operation quantiles remain in ops above.
    $systems=@{}
    $loopPath=Join-Path $directory.FullName 'loop.jsonl'
    $playersMin=[int]::MaxValue; $playersMax=0; $npcsMin=[int]::MaxValue; $npcsMax=0
    if (Test-Path -LiteralPath $loopPath) {
        foreach ($line in [IO.File]::ReadLines($loopPath)) {
            $sample=$line | ConvertFrom-Json
            $at=(To-Instant $sample.utc)
            if ($at -lt $start -or $at -gt $end) { continue }
            $playersMin=[Math]::Min($playersMin,$sample.players); $playersMax=[Math]::Max($playersMax,$sample.players)
            $npcsMin=[Math]::Min($npcsMin,$sample.npcs); $npcsMax=[Math]::Max($npcsMax,$sample.npcs)
            foreach ($entry in $sample.measurements.PSObject.Properties) {
                if (!$systems.ContainsKey($entry.Name)) { $systems[$entry.Name]=[ordered]@{name=$entry.Name;count=0L;total_ms=0.0;max_ms=0.0;max_at=''} }
                $s=$systems[$entry.Name]; $m=$entry.Value
                $s.count += $m.count; $s.total_ms += $m.total_ms
                if ($m.max_ms -gt $s.max_ms) { $s.max_ms=$m.max_ms; $s.max_at=$sample.utc }
            }
        }
        $row['loop']=[ordered]@{players_min=$playersMin;players_max=$playersMax;npcs_min=$npcsMin;npcs_max=$npcsMax;systems=@($systems.Values | ForEach-Object {[pscustomobject]$_} | Sort-Object max_ms -Descending)}
    }
    [pscustomobject]$row
})
if ($OutputFile) { $rows | ConvertTo-Json -Depth 15 | Set-Content -LiteralPath $OutputFile -Encoding UTF8 }
else { $rows }