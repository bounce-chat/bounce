<#
.SYNOPSIS
    Native PowerShell build script for Bounce on Windows (mirrors Makefile targets without GNU make/POSIX tools).

.EXAMPLE
    .\make.ps1 doctor
    .\make.ps1 arti
    .\make.ps1 oqs
    .\make.ps1 bind
    .\make.ps1 build
    .\make.ps1 build -NoBind
    .\make.ps1 run
    .\make.ps1 test
    .\make.ps1 release
    .\make.ps1 fyne
    .\make.ps1 clean
#>
[CmdletBinding()]
param(
    [Parameter(Position = 0)]
    [ValidateSet("help", "doctor", "arti", "oqs", "bind", "test", "build", "run", "release", "fyne", "clean")]
    [string]$Target = "build",

    [ValidateSet("amd64", "arm64")]
    [string]$Arch = "amd64",

    [string]$Version = "",

    [switch]$NoBind,

    [switch]$NoInstaller,

    # Optional code-signing command template (e.g. 'signtool sign /fd SHA256 /tr http://timestamp.digicert.com /td SHA256 /sha1 <thumbprint> "{file}"').
    # May also be supplied via $env:BOUNCE_SIGN_CMD. When unset, binaries and installer are left unsigned.
    [string]$SignCommand = ""
)

$ErrorActionPreference = "Stop"
$RepoRoot = $PSScriptRoot

$ArchConfig = switch ($Arch) {
    "amd64" {
        @{
            GoArch      = "amd64"
            Rid         = "win-x64"
            Platform    = "x64"
            RustTriple  = "x86_64-pc-windows-gnu"
            PreferredCC = "x86_64-w64-mingw32-gcc"
            InnoArch    = "x64compatible"
        }
    }
    "arm64" {
        @{
            GoArch      = "arm64"
            Rid         = "win-arm64"
            Platform    = "ARM64"
            RustTriple  = "aarch64-pc-windows-gnullvm"
            PreferredCC = "aarch64-w64-mingw32-gcc"
            InnoArch    = "arm64"
        }
    }
}

function Invoke-Checked {
    param(
        [Parameter(Mandatory = $true)][string]$Exe,
        [string[]]$Arguments = @()
    )
    Write-Host ">> $Exe $($Arguments -join ' ')" -ForegroundColor Cyan
    & $Exe @Arguments
    if ($LASTEXITCODE -ne 0) {
        throw "Command failed with exit code ${LASTEXITCODE}: $Exe $($Arguments -join ' ')"
    }
}

function Resolve-MinGWCC {
    if ($env:WINDOWS_CC) { return $env:WINDOWS_CC }
    $preferred = Get-Command $ArchConfig.PreferredCC -ErrorAction SilentlyContinue
    if ($preferred) { return $preferred.Name }
    if ($Arch -eq "amd64") {
        $fallback = Get-Command "gcc" -ErrorAction SilentlyContinue
        if ($fallback) { return $fallback.Name }
    }
    throw "MinGW C compiler not found ($($ArchConfig.PreferredCC)). Install MinGW-w64 (e.g. WinLibs or TDM-GCC-64) and ensure it is on PATH."
}

function Resolve-RustObjcopy {
    if ($env:OBJCOPY) { return $env:OBJCOPY }
    $rustc = Get-Command rustc -ErrorAction SilentlyContinue
    if ($rustc) {
        $sysroot = (& rustc --print sysroot 2>$null)
        if ($LASTEXITCODE -eq 0 -and $sysroot) {
            $found = Get-ChildItem -Path (Join-Path $sysroot.Trim() "lib\rustlib\*\bin\rust-objcopy.exe") -ErrorAction SilentlyContinue | Select-Object -First 1
            if ($found) { return $found.FullName }
        }
    }
    $llvm = Get-Command llvm-objcopy -ErrorAction SilentlyContinue
    if ($llvm) { return $llvm.Source }
    throw "rust-objcopy.exe / llvm-objcopy not found. Run: rustup component add llvm-tools"
}

function Resolve-InnoSetup {
    if ($env:ISCC -and (Test-Path $env:ISCC)) { return $env:ISCC }
    $onPath = Get-Command iscc -ErrorAction SilentlyContinue
    if ($onPath) { return $onPath.Source }
    $candidates = @(
        (Join-Path $env:LOCALAPPDATA "Programs\Inno Setup 6\ISCC.exe"),
        "C:\Program Files (x86)\Inno Setup 6\ISCC.exe",
        "C:\Program Files\Inno Setup 6\ISCC.exe"
    )
    foreach ($p in $candidates) {
        if ($p -and (Test-Path $p)) { return $p }
    }
    return $null
}

function Invoke-CodeSign {
    param([Parameter(Mandatory = $true)][string]$FilePath)
    $cmdTemplate = if ($SignCommand) { $SignCommand } else { $env:BOUNCE_SIGN_CMD }
    if (-not $cmdTemplate) { return }
    $resolved = $cmdTemplate.Replace("{file}", $FilePath)
    Write-Host ">> signing $FilePath" -ForegroundColor Cyan
    & cmd.exe /c $resolved
    if ($LASTEXITCODE -ne 0) {
        throw "Code signing failed with exit code ${LASTEXITCODE} for $FilePath"
    }
}

function Get-RepoVersion {
    if ($Version) { return $Version }
    $makefilePath = Join-Path $RepoRoot "Makefile"
    if (Test-Path $makefilePath) {
        foreach ($line in Get-Content $makefilePath) {
            if ($line -match '^VERSION\s*\?=\s*(.+)$') {
                return $Matches[1].Trim()
            }
        }
    }
    throw "Could not determine VERSION from Makefile; pass -Version explicitly."
}

function Test-VersionSync {
    param([string]$Ver)
    $pkgbuildPath = Join-Path $RepoRoot "ui\dist\aur\bounce\PKGBUILD"
    if (-not (Test-Path $pkgbuildPath)) { return }
    $pkgver = ""
    foreach ($line in Get-Content $pkgbuildPath) {
        if ($line -match '^pkgver=(.+)$') {
            $pkgver = $Matches[1].Trim()
            break
        }
    }
    if ($pkgver -and $pkgver -ne $Ver) {
        throw "VERSION=$Ver disagrees with ui/dist/aur/bounce/PKGBUILD pkgver=$pkgver. Reconcile them before cutting a release."
    }
}

function Invoke-Doctor {
    Write-Host "Bounce Windows build environment check (arch: $Arch -> $($ArchConfig.RustTriple))" -ForegroundColor Green
    $ok = $true

    $checks = @(
        @{ Name = "git";    Cmd = "git";    Args = @("--version") },
        @{ Name = "go";     Cmd = "go";     Args = @("version") },
        @{ Name = "rustc";  Cmd = "rustc";  Args = @("--version") },
        @{ Name = "cargo";  Cmd = "cargo";  Args = @("--version") },
        @{ Name = "dotnet"; Cmd = "dotnet"; Args = @("--version") }
    )
    foreach ($c in $checks) {
        $found = Get-Command $c.Cmd -ErrorAction SilentlyContinue
        if ($found) {
            $ver = (& $c.Cmd @($c.Args) 2>&1 | Select-Object -First 1)
            Write-Host ("  [OK]      {0,-14} {1}" -f $c.Name, $ver)
        } else {
            Write-Host ("  [MISSING] {0,-14} not on PATH" -f $c.Name) -ForegroundColor Red
            $ok = $false
        }
    }

    try {
        $cc = Resolve-MinGWCC
        $ccVer = (& $cc --version 2>&1 | Select-Object -First 1)
        if ($ccVer -match 'tdm') {
            Write-Host ("  [ERROR]   {0,-14} {1} (TDM-GCC omits libgcc_eh.a; install BrechtSanders.WinLibs.POSIX.MSVCRT)" -f "mingw gcc", $ccVer) -ForegroundColor Red
            $ok = $false
        } else {
            Write-Host ("  [OK]      {0,-14} {1} ({2})" -f "mingw gcc", $ccVer, $cc)
        }
    } catch {
        Write-Host ("  [MISSING] {0,-14} {1}" -f "mingw gcc", $_.Exception.Message) -ForegroundColor Red
        $ok = $false
    }

    $rustup = Get-Command rustup -ErrorAction SilentlyContinue
    if ($rustup) {
        $targets = & rustup target list --installed 2>$null
        if ($targets -contains $ArchConfig.RustTriple) {
            Write-Host ("  [OK]      {0,-14} {1}" -f "rust target", $ArchConfig.RustTriple)
        } else {
            Write-Host ("  [MISSING] {0,-14} run: rustup target add {1}" -f "rust target", $ArchConfig.RustTriple) -ForegroundColor Red
            $ok = $false
        }
    }

    try {
        $objcopy = Resolve-RustObjcopy
        Write-Host ("  [OK]      {0,-14} {1}" -f "objcopy", $objcopy)
    } catch {
        Write-Host ("  [MISSING] {0,-14} {1}" -f "objcopy", $_.Exception.Message) -ForegroundColor Red
        $ok = $false
    }

    $artiCrate = Join-Path $RepoRoot "network\tor\go-arti\rust\arti-ffi\Cargo.toml"
    if (Test-Path $artiCrate) {
        Write-Host ("  [OK]      {0,-14} submodule present" -f "go-arti")
    } else {
        Write-Host ("  [MISSING] {0,-14} run: git submodule update --init --recursive" -f "go-arti") -ForegroundColor Red
        $ok = $false
    }

    $artiLib = Join-Path $RepoRoot "network\tor\go-arti\lib\windows_$($ArchConfig.GoArch)\libarti_ffi.a"
    if (Test-Path $artiLib) {
        $mb = [Math]::Round((Get-Item $artiLib).Length / 1MB, 1)
        Write-Host ("  [OK]      {0,-14} built ({1} MB)" -f "libarti_ffi.a", $mb)
    } else {
        Write-Host ("  [INFO]    {0,-14} not built yet (run: .\make.ps1 arti)" -f "libarti_ffi.a") -ForegroundColor Yellow
    }

    $cmake = Get-Command cmake -ErrorAction SilentlyContinue
    if ($cmake) {
        $ver = (& cmake --version 2>&1 | Select-Object -First 1)
        Write-Host ("  [OK]      {0,-14} {1}" -f "cmake", $ver)
    } else {
        Write-Host ("  [MISSING] {0,-14} not on PATH (needed to build liboqs)" -f "cmake") -ForegroundColor Red
        $ok = $false
    }

    $oqsCMake = Join-Path $RepoRoot "encryption\oqs\liboqs\CMakeLists.txt"
    if (Test-Path $oqsCMake) {
        Write-Host ("  [OK]      {0,-14} submodule present" -f "liboqs")
    } else {
        Write-Host ("  [MISSING] {0,-14} run: git submodule update --init --recursive" -f "liboqs") -ForegroundColor Red
        $ok = $false
    }

    $oqsLib = Join-Path $RepoRoot "encryption\oqs\lib\windows_$($ArchConfig.GoArch)\liboqs.a"
    if (Test-Path $oqsLib) {
        $kb = [Math]::Round((Get-Item $oqsLib).Length / 1KB, 0)
        Write-Host ("  [OK]      {0,-14} built ({1} KB)" -f "liboqs.a", $kb)
    } else {
        Write-Host ("  [INFO]    {0,-14} not built yet (run: .\make.ps1 oqs)" -f "liboqs.a") -ForegroundColor Yellow
    }

    $iscc = Resolve-InnoSetup
    if ($iscc) {
        Write-Host ("  [OK]      {0,-14} {1}" -f "inno setup", $iscc)
    } else {
        Write-Host ("  [WARN]    {0,-14} not installed (only needed for release installer; winget install JRSoftware.InnoSetup)" -f "inno setup") -ForegroundColor Yellow
    }

    if (-not $ok) {
        throw "One or more required build prerequisites are missing."
    }
}

function Invoke-Arti {
    $goArtiDir = Join-Path $RepoRoot "network\tor\go-arti"
    $crateDir = Join-Path $goArtiDir "rust\arti-ffi"
    if (-not (Test-Path (Join-Path $crateDir "Cargo.toml"))) {
        throw "network/tor/go-arti submodule is not initialized. Run: git submodule update --init --recursive"
    }

    $triple = $ArchConfig.RustTriple
    $outDir = Join-Path $goArtiDir "lib\windows_$($ArchConfig.GoArch)"
    $outLib = Join-Path $outDir "libarti_ffi.a"
    $rawLib = Join-Path $crateDir "target\$triple\release\libarti_ffi.a"
    $objcopy = Resolve-RustObjcopy

    $prevRustFlags = $env:RUSTFLAGS
    $prevGOOS = $env:GOOS
    $prevGOARCH = $env:GOARCH
    $prevCGO = $env:CGO_ENABLED
    $prevGOFLAGS = $env:GOFLAGS

    Push-Location $crateDir
    try {
        $remap = "--remap-path-prefix=$HOME=/builder --remap-path-prefix=$goArtiDir=/src"
        $env:RUSTFLAGS = if ($prevRustFlags) { "$prevRustFlags $remap" } else { $remap }

        Invoke-Checked "cargo" @("build", "--release", "--target", $triple)

        New-Item -ItemType Directory -Force -Path $outDir | Out-Null
        Invoke-Checked $objcopy @("--remove-section=.llvmbc", "--remove-section=.llvmcmd", $rawLib, $outLib)

        # Verify LLVM bitcode section was actually stripped (matches go-arti/Makefile).
        $rawText = [System.IO.File]::ReadAllText($outLib, [System.Text.Encoding]::GetEncoding("ISO-8859-1"))
        if ($rawText.Contains(".llvmbc")) {
            Remove-Item -Force $outLib -ErrorAction SilentlyContinue
            throw "$objcopy exited 0 but left .llvmbc bitcode in libarti_ffi.a."
        }

        Write-Host ">> wrote $outLib" -ForegroundColor Green

        # Stamp Rust source fingerprint into internal/arti/libstamp.go so Go's build cache notices changes.
        Set-Location $goArtiDir
        $env:GOOS = $null
        $env:GOARCH = $null
        $env:CGO_ENABLED = $null
        $env:GOFLAGS = $null
        Invoke-Checked "go" @("run", "./tools/stamp")
    }
    finally {
        $env:RUSTFLAGS = $prevRustFlags
        $env:GOOS = $prevGOOS
        $env:GOARCH = $prevGOARCH
        $env:CGO_ENABLED = $prevCGO
        $env:GOFLAGS = $prevGOFLAGS
        Pop-Location
    }
}

function Invoke-OQS {
    $oqsDir = Join-Path $RepoRoot "encryption\oqs"
    $srcDir = Join-Path $oqsDir "liboqs"
    if (-not (Test-Path (Join-Path $srcDir "CMakeLists.txt"))) {
        throw "encryption/oqs/liboqs submodule is not initialized. Run: git submodule update --init --recursive"
    }

    $cc = Resolve-MinGWCC
    $platform = "windows_$($ArchConfig.GoArch)"
    $buildDir = Join-Path $oqsDir "build\$platform"
    $outDir = Join-Path $oqsDir "lib\$platform"

    $gen = if (Get-Command ninja -ErrorAction SilentlyContinue) { "Ninja" } else { "MinGW Makefiles" }

    $prevGOOS = $env:GOOS
    $prevGOARCH = $env:GOARCH
    $prevCGO = $env:CGO_ENABLED
    $prevGOFLAGS = $env:GOFLAGS

    Push-Location $oqsDir
    try {
        if (Test-Path $buildDir) { Remove-Item -Recurse -Force $buildDir }
        if (Test-Path $outDir) { Remove-Item -Recurse -Force $outDir }
        New-Item -ItemType Directory -Force -Path $outDir | Out-Null

        Invoke-Checked "cmake" @(
            "-G", $gen,
            "-S", $srcDir,
            "-B", $buildDir,
            "-DCMAKE_BUILD_TYPE=Release",
            "-DBUILD_SHARED_LIBS=OFF",
            "-DOQS_USE_OPENSSL=OFF",
            "-DOQS_BUILD_ONLY_LIB=ON",
            "-DOQS_DIST_BUILD=ON",
            "-DOQS_MINIMAL_BUILD=KEM_hqc_5;SIG_mayo_5",
            "-DCMAKE_C_COMPILER=$cc",
            "-DCMAKE_INSTALL_PREFIX=$outDir"
        )
        Invoke-Checked "cmake" @("--build", $buildDir)
        Invoke-Checked "cmake" @("--install", $buildDir)

        $installedLib = Join-Path $outDir "lib\liboqs.a"
        Move-Item -Force $installedLib (Join-Path $outDir "liboqs.a")
        Remove-Item -Recurse -Force (Join-Path $outDir "lib")

        Write-Host ">> wrote $(Join-Path $outDir 'liboqs.a')" -ForegroundColor Green

        $env:GOOS = $null
        $env:GOARCH = $null
        $env:CGO_ENABLED = $null
        $env:GOFLAGS = $null
        Invoke-Checked "go" @("run", "./tools/stamp")
    }
    finally {
        $env:GOOS = $prevGOOS
        $env:GOARCH = $prevGOARCH
        $env:CGO_ENABLED = $prevCGO
        $env:GOFLAGS = $prevGOFLAGS
        Pop-Location
    }
}

function Invoke-Bind {
    $artiLib = Join-Path $RepoRoot "network\tor\go-arti\lib\windows_$($ArchConfig.GoArch)\libarti_ffi.a"
    if (-not (Test-Path $artiLib)) {
        throw "Missing $artiLib. Build Arti first with: .\make.ps1 arti"
    }
    $oqsLib = Join-Path $RepoRoot "encryption\oqs\lib\windows_$($ArchConfig.GoArch)\liboqs.a"
    if (-not (Test-Path $oqsLib)) {
        throw "Missing $oqsLib. Build liboqs first with: .\make.ps1 oqs"
    }

    $cc = Resolve-MinGWCC
    $nativeDir = Join-Path $RepoRoot "ui\windows\Bounce\Native"
    New-Item -ItemType Directory -Force -Path $nativeDir | Out-Null

    $prevCC = $env:CC
    $prevCGO = $env:CGO_ENABLED
    $prevGOOS = $env:GOOS
    $prevGOARCH = $env:GOARCH

    Push-Location $RepoRoot
    try {
        $rev = ""
        $mod = "false"
        if (Get-Command git -ErrorAction SilentlyContinue) {
            $revOut = & git rev-parse HEAD 2>$null
            if ($LASTEXITCODE -eq 0 -and $revOut) { $rev = $revOut.Trim() }
            $porcelain = & git status --porcelain 2>$null
            if ($LASTEXITCODE -eq 0 -and $porcelain) { $mod = "true" }
        }

        $env:CC = $cc
        $env:CGO_ENABLED = "1"
        $env:GOOS = "windows"
        $env:GOARCH = $ArchConfig.GoArch

        $ldflags = "-s -w -extldflags=-static-libgcc -X github.com/bounce-chat/bounce/chat.buildRevision=$rev -X github.com/bounce-chat/bounce/chat.buildModified=$mod"
        Invoke-Checked "go" @(
            "build",
            "-buildmode=c-shared",
            "-ldflags=$ldflags",
            "-o", "ui\windows\Bounce\Native\bounce_engine.dll",
            "./ui/windows/goengine/dll"
        )
    }
    finally {
        $env:CC = $prevCC
        $env:CGO_ENABLED = $prevCGO
        $env:GOOS = $prevGOOS
        $env:GOARCH = $prevGOARCH
        Pop-Location
    }
}

function Invoke-Test {
    $cc = Resolve-MinGWCC
    $prevCC = $env:CC
    $prevCGO = $env:CGO_ENABLED

    Push-Location $RepoRoot
    try {
        $env:CC = $cc
        $env:CGO_ENABLED = "1"
        Invoke-Checked "go" @("test", "./ui/i18n/...", "./ui/windows/goengine/...", "-count=1")
        Invoke-Checked "dotnet" @("test", "ui\windows\Bounce.Tests\Bounce.Tests.csproj")
    }
    finally {
        $env:CC = $prevCC
        $env:CGO_ENABLED = $prevCGO
        Pop-Location
    }
}

function Get-DebugExePath {
    $debugRoot = Join-Path $RepoRoot "ui\windows\Bounce\bin\$($ArchConfig.Platform)\Debug"
    if (Test-Path $debugRoot) {
        $found = Get-ChildItem -Path $debugRoot -Filter "Bounce.exe" -Recurse -ErrorAction SilentlyContinue |
            Sort-Object LastWriteTime -Descending |
            Select-Object -First 1
        if ($found) { return $found.FullName }
    }
    return $null
}

function Invoke-Build {
    if (-not $NoBind) {
        Invoke-Bind
    }
    Push-Location $RepoRoot
    try {
        Invoke-Checked "dotnet" @(
            "build",
            "ui\windows\Bounce\Bounce.csproj",
            "-c", "Debug",
            "-p:Platform=$($ArchConfig.Platform)"
        )
        $exe = Get-DebugExePath
        if ($exe) {
            Write-Host ">> built $exe" -ForegroundColor Green
        }
    }
    finally {
        Pop-Location
    }
}

function Invoke-Run {
    Invoke-Build
    $exe = Get-DebugExePath
    if (-not $exe) {
        throw "Could not find built Bounce.exe under ui\windows\Bounce\bin\$($ArchConfig.Platform)\Debug"
    }
    Write-Host ">> launching $exe" -ForegroundColor Cyan
    & $exe
}

function Invoke-Release {
    $ver = Get-RepoVersion
    Test-VersionSync -Ver $ver
    if (-not $NoBind) {
        Invoke-Bind
    }
    Push-Location $RepoRoot
    try {
        $releasesDir = Join-Path $RepoRoot "releases"
        New-Item -ItemType Directory -Force -Path $releasesDir | Out-Null

        if (-not $NoInstaller) {
            $iscc = Resolve-InnoSetup
            if (-not $iscc) {
                throw "Inno Setup (ISCC.exe) not found. Install it with: winget install --id JRSoftware.InnoSetup -e (or pass -NoInstaller for the folder only)."
            }
        }

        $publishDir = if ($NoInstaller) {
            Join-Path $releasesDir "Bounce-$ver-$($ArchConfig.Rid)"
        } else {
            Join-Path $RepoRoot "ui\windows\Bounce\obj\publish-$($ArchConfig.Rid)"
        }
        if (Test-Path $publishDir) {
            Remove-Item -Recurse -Force $publishDir
        }

        Invoke-Checked "dotnet" @(
            "publish",
            "ui\windows\Bounce\Bounce.csproj",
            "-c", "Release",
            "-r", $ArchConfig.Rid,
            "-p:Platform=$($ArchConfig.Platform)",
            "-p:SelfContained=true",
            "-p:WindowsAppSDKSelfContained=true",
            "-o", $publishDir
        )

        # Sign primary binaries before packing into the installer (no-op when signing is unconfigured).
        Invoke-CodeSign -FilePath (Join-Path $publishDir "Bounce.exe")
        $dllPath = Join-Path $publishDir "bounce_engine.dll"
        if (Test-Path $dllPath) { Invoke-CodeSign -FilePath $dllPath }

        if ($NoInstaller) {
            Write-Host ">> published standalone folder to $publishDir\Bounce.exe" -ForegroundColor Green
            return
        }

        try {
            $issPath = Join-Path $RepoRoot "ui\dist\windows\bounce.iss"
            $setupBase = "Bounce-$ver-$($ArchConfig.Rid)-setup"
            Invoke-Checked $iscc @(
                "/DMyAppVersion=$ver",
                "/DPublishDir=$publishDir",
                "/DOutputDir=$releasesDir",
                "/DOutputBaseFilename=$setupBase",
                "/DSourceRepo=$RepoRoot",
                "/DArchAllowed=$($ArchConfig.InnoArch)",
                $issPath
            )
        }
        finally {
            if (Test-Path $publishDir) {
                Remove-Item -Recurse -Force $publishDir
            }
        }

        $setupExe = Join-Path $releasesDir "$setupBase.exe"
        Invoke-CodeSign -FilePath $setupExe
        $mb = [Math]::Round((Get-Item $setupExe).Length / 1MB, 1)
        Write-Host ">> built installer $setupExe ($mb MB)" -ForegroundColor Green
    }
    finally {
        Pop-Location
    }
}

function Invoke-Fyne {
    $artiLib = Join-Path $RepoRoot "network\tor\go-arti\lib\windows_$($ArchConfig.GoArch)\libarti_ffi.a"
    if (-not (Test-Path $artiLib)) {
        throw "Missing $artiLib. Build Arti first with: .\make.ps1 arti"
    }

    $cc = Resolve-MinGWCC
    $prevCC = $env:CC
    $prevCGO = $env:CGO_ENABLED
    $prevGOOS = $env:GOOS
    $prevGOARCH = $env:GOARCH

    Push-Location $RepoRoot
    try {
        $env:CC = $cc
        $env:CGO_ENABLED = "1"
        $env:GOOS = "windows"
        $env:GOARCH = $ArchConfig.GoArch

        Invoke-Checked "go" @(
            "build",
            "-ldflags=-H windowsgui",
            "-o", "Bounce.exe",
            "."
        )
        Write-Host ">> built $(Join-Path $RepoRoot 'Bounce.exe')" -ForegroundColor Green
    }
    finally {
        $env:CC = $prevCC
        $env:CGO_ENABLED = $prevCGO
        $env:GOOS = $prevGOOS
        $env:GOARCH = $prevGOARCH
        Pop-Location
    }
}

function Invoke-Clean {
    $paths = @(
        "ui\windows\Bounce\bin",
        "ui\windows\Bounce\obj",
        "ui\windows\Bounce.Tests\bin",
        "ui\windows\Bounce.Tests\obj",
        "ui\windows\Bounce\Native\bounce_engine.dll",
        "ui\windows\Bounce\Native\bounce_engine.h"
    )
    foreach ($rel in $paths) {
        $full = Join-Path $RepoRoot $rel
        if (Test-Path $full) {
            Remove-Item -Recurse -Force $full
            Write-Host ">> removed $rel"
        }
    }
}

switch ($Target) {
    "help" {
        Write-Host "Usage: .\make.ps1 <target> [-Arch amd64|arm64] [-Version <ver>] [-NoBind] [-NoInstaller] [-SignCommand <cmd>]"
        Write-Host ""
        Write-Host "Targets:"
        Write-Host "  doctor   Check installed Windows build prerequisites (git, go, gcc, rust, dotnet, inno setup)"
        Write-Host "  arti     Build network/tor/go-arti static library (libarti_ffi.a) and stamp it"
        Write-Host "  oqs      Build encryption/oqs static library (liboqs.a) and stamp it"
        Write-Host "  bind     Build ui\windows\Bounce\Native\bounce_engine.dll"
        Write-Host "  test     Run i18n, Go bridge, and WinUI C# unit tests"
        Write-Host "  build    Build bounce_engine.dll (unless -NoBind) and Debug WinUI 3 app"
        Write-Host "  run      Build (unless -NoBind skips Go) and launch the Debug WinUI 3 app"
        Write-Host "  release  Verify version, build DLL, publish self-contained app, and build Inno Setup installer in releases\"
        Write-Host "  fyne     Build the legacy Fyne desktop binary (Bounce.exe) in the repo root"
        Write-Host "  clean    Remove WinUI build artifacts and generated bounce_engine.dll/.h"
    }
    "doctor"  { Invoke-Doctor }
    "arti"    { Invoke-Arti }
    "oqs"     { Invoke-OQS }
    "bind"    { Invoke-Bind }
    "test"    { Invoke-Test }
    "build"   { Invoke-Build }
    "run"     { Invoke-Run }
    "release" { Invoke-Release }
    "fyne"    { Invoke-Fyne }
    "clean"   { Invoke-Clean }
}
