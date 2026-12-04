# Optional, explicit setup of a PRIVATE official Irodori environment.
# Does not install tools globally or modify CODE27 Companion.
[CmdletBinding()]
param([string]$UvPath = 'uv', [string]$GitPath = 'git')
$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest
function Invoke-Checked {
    param([string]$File, [string[]]$Arguments)
    & $File @Arguments
    if ($LASTEXITCODE -ne 0) { throw "$File exited with code $LASTEXITCODE" }
}
try {
    $uv = (Get-Command $UvPath -ErrorAction Stop).Source
    $git = (Get-Command $GitPath -ErrorAction Stop).Source
    if (Get-Process -Name IrodoriLab -ErrorAction SilentlyContinue) {
        throw 'Close IrodoriLab before preparing its private environment.'
    }
    Write-Host 'This OPTIONAL setup downloads the official source, private Python, and CUDA packages.'
    Write-Host 'Several GB of download/storage may be required. Model weights are NOT downloaded here.'
    Write-Host 'Only the data subfolder beside this script is changed. No administrator access is needed.'
    Write-Host 'The existing Companion Python environment is NOT upgraded or modified.'
    if ((Read-Host 'Type YES to continue') -cne 'YES') { Write-Host 'Cancelled.'; exit 0 }
    $data = Join-Path $PSScriptRoot 'data'
    $runtime = Join-Path $data 'runtime'
    $repo = Join-Path $runtime 'Irodori-TTS'
    New-Item -ItemType Directory -Path $runtime -Force | Out-Null
    if (-not (Test-Path -LiteralPath $repo)) {
        Invoke-Checked -File $git -Arguments @('clone','--depth','1','https://github.com/Aratako/Irodori-TTS.git',$repo)
    } else {
        if (-not (Test-Path -LiteralPath (Join-Path $repo '.git'))) { throw 'Existing directory is not a Git checkout. Choose a fresh package folder.' }
        $origin = (& $git -C $repo config --get remote.origin.url | Out-String).Trim()
        if ($LASTEXITCODE -ne 0 -or $origin -ne 'https://github.com/Aratako/Irodori-TTS.git') { throw 'Unexpected repository origin; stopped.' }
        $dirty = (& $git -C $repo status --porcelain --untracked-files=no | Out-String).Trim()
        if ($LASTEXITCODE -ne 0 -or $dirty) { throw 'Repository has tracked changes; refusing to replace or modify them.' }
        Write-Host 'Using existing private checkout; no pull, reset, or deletion is performed.'
    }
    if (-not (Test-Path -LiteralPath (Join-Path $repo 'uv.lock'))) { throw 'Official uv.lock is absent; refusing an unlocked install.' }
    $env:UV_CACHE_DIR = Join-Path $data 'uv-cache'
    $env:UV_PYTHON_INSTALL_DIR = Join-Path $data 'python'
    $env:UV_PROJECT_ENVIRONMENT = Join-Path $repo '.venv'
    $env:UV_PYTHON_PREFERENCE = 'only-managed'
    # Clear inherited active-venv selection in THIS setup process only.
    Remove-Item Env:VIRTUAL_ENV -ErrorAction SilentlyContinue
    Push-Location $repo
    try { Invoke-Checked -File $uv -Arguments @('sync','--frozen','--extra','cu128','--python','3.11') }
    finally { Pop-Location }
    $python = Join-Path $repo '.venv\Scripts\python.exe'
    if (-not (Test-Path -LiteralPath $python)) { throw 'Private python.exe was not created.' }
    $sha = (& $git -C $repo rev-parse HEAD | Out-String).Trim()
    if ($LASTEXITCODE -ne 0) { throw 'Unable to record source revision.' }
    $record = [ordered]@{ source_url='https://github.com/Aratako/Irodori-TTS.git'; commit=$sha; prepared_at=(Get-Date -Format o); python=$python; source_dir=$repo; cache_dir=(Join-Path $data 'hf-cache'); command='uv sync --frozen --extra cu128 --python 3.11'; windows_validation='Run environment diagnosis and a short real synthesis in IrodoriLab.' }
    [IO.File]::WriteAllText((Join-Path $data 'isolated-runtime.json'),($record | ConvertTo-Json -Depth 5),[Text.UTF8Encoding]::new($false))
    Write-Host "`nPrepared. Open IrodoriLab and select:"
    Write-Host "Python: $python"
    Write-Host "Source: $repo"
    Write-Host 'Existing app settings were not overwritten. Use Environment Diagnosis before synthesis.'
    Write-Host 'Missing model assets require explicit download permission in the app.'
} catch {
    Write-Error $_
    exit 1
}
