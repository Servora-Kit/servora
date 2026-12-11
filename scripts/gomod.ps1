# Multi-module topological runner, lockstep version verifier, and release tag helper (PowerShell).
# Always executes with GOWORK=off so repository gates never depend on an untracked parent go.work.

$ErrorActionPreference = "Stop"
$env:GOWORK = "off"

$ScriptDir = Split-Path -Parent $MyInvocation.MyCommand.Definition
$RootDir = (Resolve-Path (Join-Path $ScriptDir "..")).Path

$ExcludedDirs = @(
    ".git", ".gitnexus", ".claude", ".opencode", ".codegraph",
    ".agent", ".agents", ".omp", "node_modules", "dist", "vendor", "testdata"
)

function Show-Usage {
    @"
Usage: ./scripts/gomod.ps1 <command> [args...]

Commands:
  list                      List all Go module relative paths in topological order
  tidy                      Run 'go mod tidy' across all modules in topological order
  dep                       Run 'go mod download' across all modules in topological order
  fmt                       Run 'go fmt ./...' across all modules
  vet                       Run 'go vet ./...' across all modules
  build [args...]           Run 'CGO_ENABLED=0 go build ./...' across all modules
  lint [args...]            Run 'golangci-lint run ./...' across all modules
  test [args...]            Run 'go test -short -race -count=1 ./...' across all modules
  test-all [args...]        Run 'go test -race -count=1 ./...' across all modules
  verify-versions [vX.Y.Z]  Verify all intra-repo module requires share the same version and valid local replaces
  sync-version <vX.Y.Z>     Update all intra-repo module requires to <vX.Y.Z> and run topological tidy
  tag <vX.Y.Z>              Create local root tag <vX.Y.Z> and <subpath>/<vX.Y.Z> tags for all child modules
"@ | Write-Host
}

function Get-ModuleInfo {
    param([string]$RelPath, [string]$RootMod)
    $ModDir = if ($RelPath -eq ".") { $RootDir } else { Join-Path $RootDir ($RelPath -replace "/", [IO.Path]::DirectorySeparatorChar) }
    $RawJson = & go -C $ModDir mod edit -json
    if ($LASTEXITCODE -ne 0) { throw "go mod edit -json failed in $RelPath" }
    $Parsed = $RawJson | ConvertFrom-Json

    $IntraReqs = @()
    if ($Parsed.Require) {
        foreach ($r in $Parsed.Require) {
            if ($r.Path -eq $RootMod -or $r.Path.StartsWith("$RootMod/")) {
                $IntraReqs += [PSCustomObject]@{ Path = $r.Path; Version = $r.Version }
            }
        }
    }

    $IntraReps = @{}
    if ($Parsed.Replace) {
        foreach ($rep in $Parsed.Replace) {
            if ($rep.Old.Path -eq $RootMod -or $rep.Old.Path.StartsWith("$RootMod/")) {
                $IntraReps[$rep.Old.Path] = $rep.New.Path
            }
        }
    }

    return [PSCustomObject]@{
        RelPath   = $RelPath
        Dir       = $ModDir
        ModPath   = $Parsed.Module.Path
        Requires  = $IntraReqs
        Replaces  = $IntraReps
    }
}

function Get-RootModulePath {
    $RawJson = & go -C $RootDir mod edit -json
    if ($LASTEXITCODE -ne 0) { throw "go mod edit -json failed at root" }
    return ($RawJson | ConvertFrom-Json).Module.Path
}

function Get-RawModuleRelPaths {
    $Results = New-Object System.Collections.Generic.List[string]
    function Walk-Dir([string]$CurrentDir, [string]$RelPrefix) {
        $GoModFile = Join-Path $CurrentDir "go.mod"
        if (Test-Path -LiteralPath $GoModFile -PathType Leaf) {
            $Results.Add($(if ($RelPrefix -eq "") { "." } else { $RelPrefix }))
        }
        foreach ($Child in (Get-ChildItem -LiteralPath $CurrentDir -Directory | Sort-Object Name)) {
            if ($ExcludedDirs -contains $Child.Name) { continue }
            $NextRel = if ($RelPrefix -eq "") { $Child.Name } else { "$RelPrefix/$($Child.Name)" }
            Walk-Dir -CurrentDir $Child.FullName -RelPrefix $NextRel
        }
    }
    Walk-Dir -CurrentDir $RootDir -RelPrefix ""
    return ($Results | Sort-Object -Culture "en-US")
}

function Get-TopologicalModules {
    $RootMod = Get-RootModulePath
    $Infos = @()
    foreach ($Rel in (Get-RawModuleRelPaths)) {
        $Infos += Get-ModuleInfo -RelPath $Rel -RootMod $RootMod
    }

    $ResolvedSet = New-Object 'System.Collections.Generic.HashSet[string]'
    $Ordered = New-Object System.Collections.Generic.List[object]
    $Remaining = New-Object System.Collections.Generic.List[object]
    foreach ($i in $Infos) { $Remaining.Add($i) }

    while ($Remaining.Count -gt 0) {
        $Batch = New-Object System.Collections.Generic.List[object]
        $NextRemaining = New-Object System.Collections.Generic.List[object]
        foreach ($item in $Remaining) {
            $Ready = $true
            foreach ($req in $item.Requires) {
                if (-not $ResolvedSet.Contains($req.Path)) {
                    $Ready = $false
                    break
                }
            }
            if ($Ready) { $Batch.Add($item) } else { $NextRemaining.Add($item) }
        }
        if ($Batch.Count -eq 0) {
            $Names = ($NextRemaining | ForEach-Object { $_.RelPath }) -join ", "
            throw "gomod: cyclic or unresolved intra-repo module dependencies among: $Names"
        }
        foreach ($b in $Batch) {
            [void]$ResolvedSet.Add($b.ModPath)
            $Ordered.Add($b)
        }
        $Remaining = $NextRemaining
    }
    return $Ordered
}

function Assert-Semver([string]$Ver) {
    if ($Ver -notmatch '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$') {
        throw "gomod: invalid semantic version '$Ver' (expected vMAJOR.MINOR.PATCH)"
    }
}

function Invoke-InEachModule([string]$Label, [scriptblock]$Action) {
    foreach ($m in (Get-TopologicalModules)) {
        Write-Host "==> [$Label] $($m.RelPath)"
        Push-Location $m.Dir
        try {
            & $Action
            if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
        } finally {
            Pop-Location
        }
    }
}

function Test-ModuleVersions([string]$Expected = "") {
    if ($Expected -ne "") { Assert-Semver $Expected }
    $RootMod = Get-RootModulePath
    $Mods = Get-TopologicalModules
    $Locked = $Expected
    $Failed = $false

    foreach ($m in $Mods) {
        $WantName = if ($m.RelPath -eq ".") { $RootMod } else { "$RootMod/$($m.RelPath)" }
        if ($m.ModPath -ne $WantName) {
            [Console]::Error.WriteLine("gomod: $($m.RelPath)/go.mod declares module '$($m.ModPath)', want '$WantName'")
            $Failed = $true
        }
        if ($m.RelPath -eq ".") { continue }

        if ($m.Requires.Count -eq 0) {
            [Console]::Error.WriteLine("gomod: child module $($m.RelPath)/go.mod has no intra-repo require on $RootMod")
            $Failed = $true
            continue
        }

        foreach ($req in $m.Requires) {
            if ($Locked -eq "") {
                $Locked = $req.Version
            } elseif ($req.Version -ne $Locked) {
                [Console]::Error.WriteLine("gomod: version mismatch in $($m.RelPath)/go.mod: $($req.Path) requires $($req.Version), expected $Locked")
                $Failed = $true
            }

            $WantDir = if ($req.Path -eq $RootMod) {
                $RootDir
            } else {
                $Sub = $req.Path.Substring($RootMod.Length + 1) -replace "/", [IO.Path]::DirectorySeparatorChar
                Join-Path $RootDir $Sub
            }

            if (-not $m.Replaces.ContainsKey($req.Path)) {
                [Console]::Error.WriteLine("gomod: $($m.RelPath)/go.mod is missing local replace for $($req.Path)")
                $Failed = $true
            } else {
                $RepTarget = $m.Replaces[$req.Path]
                $Candidate = Join-Path $m.Dir ($RepTarget -replace "/", [IO.Path]::DirectorySeparatorChar)
                $ResolvedRep = if (Test-Path -LiteralPath $Candidate) { (Resolve-Path -LiteralPath $Candidate).Path } else { "" }
                if ($ResolvedRep -ne $WantDir) {
                    [Console]::Error.WriteLine("gomod: $($m.RelPath)/go.mod replace for $($req.Path) points to '$RepTarget' ($ResolvedRep), want '$WantDir'")
                    $Failed = $true
                }
            }
        }
    }

    if ($Failed) { exit 1 }
    $VerDisplay = if ($Locked -ne "") { $Locked } else { "no-child-modules" }
    Write-Host "Verified $($Mods.Count) Go modules in lockstep ($VerDisplay)."
}

function Sync-ModuleVersions([string]$Target) {
    if ([string]::IsNullOrWhiteSpace($Target)) {
        throw "Usage: ./scripts/gomod.ps1 sync-version <vX.Y.Z>"
    }
    Assert-Semver $Target
    $Mods = Get-TopologicalModules
    foreach ($m in $Mods) {
        if ($m.RelPath -ne ".") {
            foreach ($req in $m.Requires) {
                & go -C $m.Dir mod edit "-require=$($req.Path)@$Target"
                if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
            }
        }
        Write-Host "==> [tidy] $($m.RelPath)"
        & go -C $m.Dir mod tidy
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    }
    Test-ModuleVersions -Expected $Target
}

function New-ReleaseTags([string]$Target) {
    if ([string]::IsNullOrWhiteSpace($Target)) {
        throw "Usage: ./scripts/gomod.ps1 tag <vX.Y.Z>"
    }
    Assert-Semver $Target
    $Status = & git -C $RootDir status --porcelain
    if ($Status) {
        throw "gomod: working tree is not clean; commit or stash changes before tagging"
    }
    Test-ModuleVersions -Expected $Target

    $Tags = @($Target)
    foreach ($m in (Get-TopologicalModules)) {
        if ($m.RelPath -ne ".") { $Tags += "$($m.RelPath)/$Target" }
    }
    foreach ($t in $Tags) {
        & git -C $RootDir rev-parse -q --verify "refs/tags/$t" *> $null
        if ($LASTEXITCODE -eq 0) {
            throw "gomod: tag '$t' already exists locally"
        }
    }
    foreach ($t in $Tags) {
        & git -C $RootDir tag $t
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
        Write-Host "Created tag: $t"
    }
}

if ($args.Count -eq 0) {
    Show-Usage
    exit 1
}

$Cmd = $args[0]
$Rest = if ($args.Count -gt 1) { $args[1..($args.Count - 1)] } else { @() }

switch ($Cmd) {
    "list" {
        foreach ($m in (Get-TopologicalModules)) { Write-Output $m.RelPath }
    }
    "tidy" {
        Invoke-InEachModule "go mod tidy" { & go mod tidy @Rest }
    }
    "dep" {
        Invoke-InEachModule "go mod download" { & go mod download @Rest }
    }
    "fmt" {
        Invoke-InEachModule "go fmt" { & go fmt ./... }
    }
    "vet" {
        Invoke-InEachModule "go vet" { & go vet @Rest ./... }
    }
    "build" {
        Invoke-InEachModule "go build (CGO_ENABLED=0)" {
            $PrevCgo = $env:CGO_ENABLED
            $env:CGO_ENABLED = "0"
            try { & go build @Rest ./... } finally { $env:CGO_ENABLED = $PrevCgo }
        }
    }
    "lint" {
        Invoke-InEachModule "golangci-lint" { & golangci-lint run @Rest ./... }
    }
    "test" {
        Invoke-InEachModule "go test -short -race" { & go test -short -race -count=1 @Rest ./... }
    }
    "test-all" {
        Invoke-InEachModule "go test -race" { & go test -race -count=1 @Rest ./... }
    }
    "verify-versions" {
        $Ver = if ($Rest.Count -gt 0) { $Rest[0] } else { "" }
        Test-ModuleVersions -Expected $Ver
    }
    "sync-version" {
        $Ver = if ($Rest.Count -gt 0) { $Rest[0] } else { "" }
        Sync-ModuleVersions -Target $Ver
    }
    "tag" {
        $Ver = if ($Rest.Count -gt 0) { $Rest[0] } else { "" }
        New-ReleaseTags -Target $Ver
    }
    { $_ -in @("-h", "--help", "help") } {
        Show-Usage
    }
    default {
        [Console]::Error.WriteLine("gomod: unknown command '$Cmd'")
        Show-Usage
        exit 1
    }
}
