<#
.SYNOPSIS
    Builds DMRHub as a Windows executable.

.DESCRIPTION
    The Windows counterpart of `make build`. It builds the Vue frontend,
    runs go generate (the built-in plugins need TinyGo), and builds
    bin\DMRHub.exe with CGO disabled, stamped with the version and commit
    from git.

    The frontend's own go:generate directive runs `sh`, which plain Windows
    lacks, so this script builds the frontend with npm itself and leaves
    the internal/http package out of go generate.

    Needs on PATH: go, node/npm and git. TinyGo and Binaryen's wasm-opt
    are needed too, unless you pass -SkipGenerate. Set the TINYGO or
    WASMOPT environment variables to use ones that are not on PATH.

.PARAMETER Arch
    The target architecture: amd64 (the default) or arm64.

.PARAMETER Version
    The version to stamp in. Defaults to `git describe --tags --always --dirty`.

.PARAMETER SkipFrontend
    Reuse the frontend already in internal\http\frontend\dist.

.PARAMETER SkipGenerate
    Skip go generate, reusing the generated files already present.

.PARAMETER Plugins
    Also build the standalone plugin executables (dmrhub-parrot,
    dmrhub-locator, dmrhub-aprstext), as the releases do.

.PARAMETER OutDir
    Where to put the executables. Defaults to bin.

.EXAMPLE
    .\build.ps1
.EXAMPLE
    .\build.ps1 -Arch arm64 -Plugins
.EXAMPLE
    .\build.ps1 -SkipFrontend -SkipGenerate
#>
[CmdletBinding()]
param(
    [ValidateSet('amd64', 'arm64')]
    [string]$Arch = 'amd64',
    [string]$Version,
    [switch]$SkipFrontend,
    [switch]$SkipGenerate,
    [switch]$Plugins,
    [string]$OutDir = 'bin'
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'

$Root = $PSScriptRoot
$AppName = 'DMRHub'
$AppPath = 'github.com/USA-RedDragon/DMRHub'
$Frontend = Join-Path $Root 'internal\http\frontend'

function Write-Step([string]$Message) {
    Write-Host "--> $Message" -ForegroundColor Cyan
}

# Runs a native command and stops the build if it fails.
# Plain $args, not a [Parameter()] block: that would make this an advanced
# function, and flags such as go's -o would bind to its common parameters.
function Invoke-Native {
    $Command = $args[0]
    [string[]]$Arguments = @($args | Select-Object -Skip 1)
    & $Command @Arguments
    if ($LASTEXITCODE -ne 0) {
        throw "'$Command $($Arguments -join ' ')' failed with exit code $LASTEXITCODE"
    }
}

function Assert-Command([string]$Name, [string]$Hint) {
    if (-not (Get-Command $Name -ErrorAction SilentlyContinue)) {
        throw "$Name was not found on PATH. $Hint"
    }
}

# A PATH entry with a stray quote (such as C:\Program Files\PuTTY") breaks
# cmd.exe's PATH lookup for every entry after it, and npm runs package
# scripts through cmd.exe. Strip quotes for this process only.
$env:Path = (($env:Path -split ';') | ForEach-Object { $_.Trim('"') } | Where-Object { $_ }) -join ';'

Assert-Command 'go' 'Install Go from https://go.dev/dl/ (see go.mod for the version).'
if (-not $SkipFrontend) {
    Assert-Command 'npm' 'Install Node.js (see .node-version for the version), or pass -SkipFrontend.'
}
if (-not $SkipGenerate -and -not $env:TINYGO) {
    Assert-Command 'tinygo' 'Install TinyGo from https://tinygo.org, set TINYGO to its path, or pass -SkipGenerate.'
}
if (-not $SkipGenerate -and -not $env:WASMOPT) {
    Assert-Command 'wasm-opt' 'TinyGo needs it to build the built-in plugins: install Binaryen from https://github.com/WebAssembly/binaryen/releases and put its bin folder on PATH, set WASMOPT to its path, or pass -SkipGenerate.'
}

Push-Location $Root
try {
    # Version and commit, as goreleaser stamps them.
    $Commit = 'none'
    if (Get-Command git -ErrorAction SilentlyContinue) {
        $c = git rev-parse HEAD 2>$null
        if ($LASTEXITCODE -eq 0 -and $c) { $Commit = $c.Trim() }
        if (-not $Version) {
            $v = git describe --tags --always --dirty 2>$null
            if ($LASTEXITCODE -eq 0 -and $v) { $Version = $v.Trim() -replace '^v', '' }
        }
    }
    if (-not $Version) { $Version = 'dev' }

    Write-Step "Building $AppName $Version ($Commit) for windows/$Arch"

    if (-not $SkipFrontend) {
        Write-Step 'Installing JavaScript assets'
        Push-Location $Frontend
        try {
            Invoke-Native npm ci
            Write-Step 'Building Vue application'
            Invoke-Native npm run build
        } finally {
            Pop-Location
        }
    } elseif (-not (Test-Path (Join-Path $Frontend 'dist'))) {
        throw "-SkipFrontend was given, but $Frontend\dist does not exist. Build the frontend first."
    }

    Write-Step 'Downloading Go modules'
    Invoke-Native go mod download

    if (-not $SkipGenerate) {
        # Everything but internal/http, whose directive needs sh. The
        # frontend was built above in its place. Generate runs for the
        # host, so leave GOOS/GOARCH unset here.
        Write-Step 'Running go generate'
        $packages = go list -e ./... | Where-Object {
            $_ -and $_ -ne "$AppPath/internal/http" -and $_ -notmatch '/node_modules/'
        }
        if ($LASTEXITCODE -ne 0) { throw 'go list failed' }
        Invoke-Native go generate @packages
    }

    $OutPath = if ([System.IO.Path]::IsPathRooted($OutDir)) { $OutDir } else { Join-Path $Root $OutDir }
    New-Item -ItemType Directory -Force -Path $OutPath | Out-Null

    $targets = [ordered]@{ "$AppName.exe" = '.' }
    if ($Plugins) {
        $targets['dmrhub-parrot.exe']   = './plugins/parrot/cmd/parrot'
        $targets['dmrhub-locator.exe']  = './plugins/locator/cmd/locator'
        $targets['dmrhub-aprstext.exe'] = './plugins/aprstext/cmd/aprstext'
    }

    $ldflags = "-s -w -X main.version=$Version -X main.commit=$Commit"

    $saved = @{ GOOS = $env:GOOS; GOARCH = $env:GOARCH; CGO_ENABLED = $env:CGO_ENABLED }
    try {
        $env:GOOS = 'windows'
        $env:GOARCH = $Arch
        $env:CGO_ENABLED = '0'
        foreach ($name in $targets.Keys) {
            $out = Join-Path $OutPath $name
            Write-Step "Building $out"
            Invoke-Native go build -trimpath "-ldflags=$ldflags" -o $out $targets[$name]
        }
    } finally {
        foreach ($k in $saved.Keys) {
            if ($null -eq $saved[$k]) { Remove-Item "env:$k" -ErrorAction SilentlyContinue }
            else { Set-Item "env:$k" -Value $saved[$k] }
        }
    }

    Write-Step 'Done'
    Get-ChildItem $OutPath -Filter *.exe | Where-Object { $targets.Contains($_.Name) } |
        Format-Table Name, @{ n = 'Size (MB)'; e = { [math]::Round($_.Length / 1MB, 1) } }, LastWriteTime -AutoSize
} finally {
    Pop-Location
}
