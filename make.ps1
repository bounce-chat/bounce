<#
.SYNOPSIS
    Native PowerShell build script for Bounce on Windows (mirrors Makefile targets without GNU make/POSIX tools).

.EXAMPLE
    .\make.ps1 doctor
    .\make.ps1 arti
    .\make.ps1 oqs
    .\make.ps1 i2pd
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
    [ValidateSet("help", "doctor", "arti", "oqs", "i2pd", "bind", "test", "build", "run", "release", "fyne", "clean")]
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

function Resolve-MinGWTool {
    param([Parameter(Mandatory = $true)][string]$ToolName)
    $ccCmd = Get-Command (Resolve-MinGWCC) -ErrorAction SilentlyContinue
    if ($ccCmd) {
        $binDir = Split-Path -Parent $ccCmd.Source
        $candidate = Join-Path $binDir "$ToolName.exe"
        if (Test-Path $candidate) { return $candidate }
    }
    $found = Get-Command $ToolName -ErrorAction SilentlyContinue
    if ($found) { return $found.Source }
    throw "MinGW tool '$ToolName' not found alongside $(Resolve-MinGWCC) or on PATH."
}

function Resolve-Perl {
    $candidates = @()
    if ($env:PERL) { $candidates += $env:PERL }
    $candidates += @(
        "C:\Strawberry\perl\bin\perl.exe",
        "C:\msys64\usr\bin\perl.exe"
    )
    $onPath = Get-Command perl -ErrorAction SilentlyContinue
    if ($onPath) { $candidates += $onPath.Source }

    foreach ($p in ($candidates | Select-Object -Unique)) {
        if ($p -and (Test-Path $p)) {
            # OpenSSL 3.x Configure requires IPC::Cmd and Locale::Maketext::Simple;
            # Git for Windows ships a stripped perl.exe that omits them.
            & $p -MIPC::Cmd -MLocale::Maketext::Simple -e "exit 0" 2>$null
            if ($LASTEXITCODE -eq 0) { return $p }
        }
    }
    throw "Full Perl with IPC::Cmd not found (needed to configure OpenSSL for libi2pd; Git for Windows' bundled perl is incomplete). Install Strawberry Perl (winget install StrawberryPerl.StrawberryPerl) or MSYS2 Perl (pacman -S perl)."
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
        Write-Host ("  [OK]      {0,-14} present" -f "go-arti")
    } else {
        Write-Host ("  [MISSING] {0,-14} expected at network/tor/go-arti/rust/arti-ffi/Cargo.toml" -f "go-arti") -ForegroundColor Red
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

    try {
        $perl = Resolve-Perl
        Write-Host ("  [OK]      {0,-14} {1}" -f "perl", $perl)
    } catch {
        Write-Host ("  [MISSING] {0,-14} {1}" -f "perl", $_.Exception.Message) -ForegroundColor Red
        $ok = $false
    }

    $i2pdCMake = Join-Path $RepoRoot "network\i2p\i2pd\build\CMakeLists.txt"
    if (Test-Path $i2pdCMake) {
        Write-Host ("  [OK]      {0,-14} submodule present" -f "i2pd")
    } else {
        Write-Host ("  [MISSING] {0,-14} run: git submodule update --init --recursive" -f "i2pd") -ForegroundColor Red
        $ok = $false
    }

    $i2pdLib = Join-Path $RepoRoot "network\i2p\lib\windows_$($ArchConfig.GoArch)\libi2pd_ffi.a"
    if (Test-Path $i2pdLib) {
        $mb = [Math]::Round((Get-Item (Join-Path $RepoRoot "network\i2p\lib\windows_$($ArchConfig.GoArch)\libi2pd.a")).Length / 1MB, 1)
        Write-Host ("  [OK]      {0,-14} built ({1} MB)" -f "libi2pd.a", $mb)
    } else {
        Write-Host ("  [INFO]    {0,-14} not built yet (run: .\make.ps1 i2pd)" -f "libi2pd.a") -ForegroundColor Yellow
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
        throw "network/tor/go-arti/rust/arti-ffi/Cargo.toml not found."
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

function Invoke-I2PD {
    $i2pDir = Join-Path $RepoRoot "network\i2p"
    $i2pdBuildCMake = Join-Path $i2pDir "i2pd\build\CMakeLists.txt"
    if (-not (Test-Path $i2pdBuildCMake)) {
        throw "network/i2p/i2pd submodule is not initialized. Run: git submodule update --init --recursive"
    }
    if ($ArchConfig.GoArch -ne "amd64") {
        throw "Native Windows libi2pd build currently supports -Arch amd64 only (got $($ArchConfig.GoArch))."
    }

    $opensslVersion = "3.5.8"
    $boostVersion = "1.92.0"
    $boostSha256 = "9bed76128d4e46755dbe818487788c6fceb6f72b378f4daa49b7e1e600d9088d"
    $zlibVersion = "1.3.1"
    $zlibSha256 = "9a93b2b7dfdac77ceba5a558a580e74667dd6fede4585b91eefb60f03b72df23"

    $platform = "windows_$($ArchConfig.GoArch)"
    $srcDir = Join-Path $i2pDir "build\src"
    $workDir = Join-Path $i2pDir "build\$platform"
    $depsPrefix = Join-Path $workDir "deps"
    $outDir = Join-Path $i2pDir "lib\$platform"
    New-Item -ItemType Directory -Force -Path $srcDir, $workDir, $depsPrefix, $outDir | Out-Null

    $cc = Resolve-MinGWTool "gcc"
    $cxx = Resolve-MinGWTool "g++"
    $ar = Resolve-MinGWTool "ar"
    $ranlib = Resolve-MinGWTool "ranlib"
    $mingwMake = Resolve-MinGWTool "mingw32-make"
    $perl = Resolve-Perl
    $jobs = [Math]::Max(1, [Environment]::ProcessorCount)
    $gen = if (Get-Command ninja -ErrorAction SilentlyContinue) { "Ninja" } else { "MinGW Makefiles" }

    $downloadAndVerify = {
        param([string]$Url, [string]$OutFile, [string]$ExpectedSha256)
        if (-not (Test-Path $OutFile)) {
            Write-Host ">> downloading $Url" -ForegroundColor Cyan
            $tmp = "$OutFile.tmp"
            Invoke-WebRequest -Uri $Url -OutFile $tmp -UseBasicParsing
            Move-Item -Force $tmp $OutFile
        }
        if ($ExpectedSha256) {
            $actual = (Get-FileHash -Algorithm SHA256 -Path $OutFile).Hash.ToLowerInvariant()
            if ($actual -ne $ExpectedSha256.ToLowerInvariant()) {
                throw "SHA-256 mismatch for $OutFile (got $actual, want $ExpectedSha256)"
            }
            Write-Host "$(Split-Path -Leaf $OutFile): OK"
        }
    }

    # 0. Fetch & verify OpenSSL, Boost, zlib sources into network/i2p/build/src
    $opensslTar = Join-Path $srcDir "openssl-$opensslVersion.tar.gz"
    $opensslShaFile = Join-Path $srcDir "openssl-$opensslVersion.tar.gz.sha256"
    & $downloadAndVerify "https://github.com/openssl/openssl/releases/download/openssl-$opensslVersion/openssl-$opensslVersion.tar.gz.sha256" $opensslShaFile ""
    $opensslExpected = ((Get-Content $opensslShaFile -Raw).Trim() -split '\s+')[0]
    & $downloadAndVerify "https://github.com/openssl/openssl/releases/download/openssl-$opensslVersion/openssl-$opensslVersion.tar.gz" $opensslTar $opensslExpected
    $opensslSrc = Join-Path $srcDir "openssl-$opensslVersion"
    if (-not (Test-Path $opensslSrc)) {
        Write-Host ">> extracting openssl-$opensslVersion" -ForegroundColor Cyan
        Invoke-Checked "tar" @("-xzf", $opensslTar, "-C", $srcDir)
    }

    $boostTar = Join-Path $srcDir "boost-$boostVersion-cmake.tar.xz"
    & $downloadAndVerify "https://github.com/boostorg/boost/releases/download/boost-$boostVersion/boost-$boostVersion-cmake.tar.xz" $boostTar $boostSha256
    $boostSrc = Join-Path $srcDir "boost-$boostVersion"
    if (-not (Test-Path $boostSrc)) {
        Write-Host ">> extracting boost-$boostVersion" -ForegroundColor Cyan
        Invoke-Checked "tar" @("-xf", $boostTar, "-C", $srcDir)
    }

    $zlibTar = Join-Path $srcDir "zlib-$zlibVersion.tar.gz"
    & $downloadAndVerify "https://github.com/madler/zlib/releases/download/v$zlibVersion/zlib-$zlibVersion.tar.gz" $zlibTar $zlibSha256
    $zlibSrc = Join-Path $srcDir "zlib-$zlibVersion"
    if (-not (Test-Path $zlibSrc)) {
        Write-Host ">> extracting zlib-$zlibVersion" -ForegroundColor Cyan
        Invoke-Checked "tar" @("-xzf", $zlibTar, "-C", $srcDir)
    }

    $ccPosix = $cc -replace '\\', '/'
    $cxxPosix = $cxx -replace '\\', '/'
    $arPosix = $ar -replace '\\', '/'
    $ranlibPosix = $ranlib -replace '\\', '/'
    $depsPosix = $depsPrefix -replace '\\', '/'

    $prevPath = $env:PATH
    $prevGOOS = $env:GOOS
    $prevGOARCH = $env:GOARCH
    $prevCGO = $env:CGO_ENABLED
    $prevGOFLAGS = $env:GOFLAGS

    Push-Location $i2pDir
    try {
        # Ensure MinGW bin precedes Git/MSYS usr/bin (for OpenSSL's perl/sh) so gcc/ar stay MinGW.
        $mingwBin = Split-Path -Parent $cc
        $perlBin = Split-Path -Parent $perl
        $env:PATH = "$mingwBin;$prevPath;$perlBin"

        # 1. Static zlib
        $zlibOutLib = Join-Path $depsPrefix "lib\libz.a"
        if (-not (Test-Path $zlibOutLib)) {
            Write-Host ">> [$platform] building static zlib $zlibVersion" -ForegroundColor Cyan
            $zlibBuild = Join-Path $workDir "zlib-build"
            if (Test-Path $zlibBuild) { Remove-Item -Recurse -Force $zlibBuild }
            Invoke-Checked "cmake" @(
                "-G", $gen,
                "-S", $zlibSrc,
                "-B", $zlibBuild,
                "-DCMAKE_BUILD_TYPE=Release",
                "-DBUILD_SHARED_LIBS=OFF",
                "-DCMAKE_POSITION_INDEPENDENT_CODE=ON",
                "-DZLIB_BUILD_EXAMPLES=OFF",
                "-DCMAKE_C_COMPILER=$ccPosix",
                "-DCMAKE_INSTALL_PREFIX=$depsPosix"
            )
            Invoke-Checked "cmake" @("--build", $zlibBuild, "--target", "zlibstatic", "-j", "$jobs")
            New-Item -ItemType Directory -Force -Path (Join-Path $depsPrefix "lib"), (Join-Path $depsPrefix "include") | Out-Null
            if (Test-Path (Join-Path $zlibBuild "libz.a")) {
                Copy-Item -Force (Join-Path $zlibBuild "libz.a") $zlibOutLib
            } else {
                Copy-Item -Force (Join-Path $zlibBuild "libzlibstatic.a") $zlibOutLib
            }
            Copy-Item -Force (Join-Path $zlibSrc "zlib.h") (Join-Path $depsPrefix "include\zlib.h")
            Copy-Item -Force (Join-Path $zlibBuild "zconf.h") (Join-Path $depsPrefix "include\zconf.h")
        }

        # 2. Static OpenSSL (mingw64)
        $sslLib = Join-Path $depsPrefix "lib\libssl.a"
        $cryptoLib = Join-Path $depsPrefix "lib\libcrypto.a"
        if (-not ((Test-Path $sslLib) -and (Test-Path $cryptoLib))) {
            Write-Host ">> [$platform] building static OpenSSL $opensslVersion (mingw64)" -ForegroundColor Cyan
            $sslBuild = Join-Path $workDir "openssl-build"
            if (Test-Path $sslBuild) { Remove-Item -Recurse -Force $sslBuild }
            New-Item -ItemType Directory -Force -Path $sslBuild | Out-Null
            Push-Location $sslBuild
            try {
                $configureScript = (Join-Path $opensslSrc "Configure") -replace '\\', '/'
                Invoke-Checked $perl @(
                    $configureScript, "mingw64",
                    "--prefix=$depsPosix",
                    "--libdir=lib",
                    "--openssldir=/nonexistent",
                    "no-autoload-config", "no-shared", "no-module", "no-dso", "no-engine", "no-tests", "no-docs", "no-apps"
                )
                Invoke-Checked $mingwMake @("-j", "$jobs", "build_libs")
                Invoke-Checked $mingwMake @("install_dev")
            }
            finally {
                Pop-Location
            }
        }

        # 3. Static Boost (program_options + header-only modules used by libi2pd)
        $boostPoLib = Get-ChildItem -Path (Join-Path $depsPrefix "lib") -Filter "libboost_program_options*.a" -ErrorAction SilentlyContinue | Select-Object -First 1
        if (-not $boostPoLib) {
            Write-Host ">> [$platform] building static Boost $boostVersion (program_options + headers)" -ForegroundColor Cyan
            $boostBuild = Join-Path $workDir "boost-build"
            if (Test-Path $boostBuild) { Remove-Item -Recurse -Force $boostBuild }
            Invoke-Checked "cmake" @(
                "-G", $gen,
                "-S", $boostSrc,
                "-B", $boostBuild,
                "-DCMAKE_BUILD_TYPE=Release",
                "-DBUILD_SHARED_LIBS=OFF",
                "-DCMAKE_POSITION_INDEPENDENT_CODE=ON",
                "-DCMAKE_C_COMPILER=$ccPosix",
                "-DCMAKE_CXX_COMPILER=$cxxPosix",
                "-DCMAKE_INSTALL_PREFIX=$depsPosix",
                "-DBOOST_ENABLE_CMAKE=ON",
                "-DBOOST_INSTALL_LAYOUT=system",
                "-DBOOST_INCLUDE_LIBRARIES=program_options;atomic;asio;beast;intrusive;property_tree;unordered;algorithm;lexical_cast;endian"
            )
            Invoke-Checked "cmake" @("--build", $boostBuild, "-j", "$jobs")
            Invoke-Checked "cmake" @("--install", $boostBuild)
            $boostPoLib = Get-ChildItem -Path (Join-Path $depsPrefix "lib") -Filter "libboost_program_options*.a" | Select-Object -First 1
        }

        $boostIncDir = Join-Path $depsPrefix "include"
        if (-not (Test-Path (Join-Path $boostIncDir "boost"))) {
            $versionedInc = Get-ChildItem -Path $boostIncDir -Directory -Filter "boost-*" -ErrorAction SilentlyContinue | Select-Object -First 1
            if ($versionedInc) { $boostIncDir = $versionedInc.FullName }
        }

        # 4. Static libi2pd.a (core router only)
        Write-Host ">> [$platform] building static libi2pd.a" -ForegroundColor Cyan
        $i2pdBuild = Join-Path $workDir "i2pd-build"
        if (Test-Path $i2pdBuild) { Remove-Item -Recurse -Force $i2pdBuild }
        Invoke-Checked "cmake" @(
            "-G", $gen,
            "-S", (Join-Path $i2pDir "i2pd\build"),
            "-B", $i2pdBuild,
            "-DCMAKE_BUILD_TYPE=Release",
            "-DBUILD_SHARED_LIBS=OFF",
            "-DCMAKE_POSITION_INDEPENDENT_CODE=ON",
            "-DWITH_LIBRARY=ON",
            "-DWITH_BINARY=OFF",
            "-DWITH_STATIC=ON",
            "-DWITH_UPNP=OFF",
            "-DWITH_TORRENTS=OFF",
            "-DBUILD_TESTING=OFF",
            "-DCMAKE_C_COMPILER=$ccPosix",
            "-DCMAKE_CXX_COMPILER=$cxxPosix",
            "-DCMAKE_AR=$arPosix",
            "-DCMAKE_RANLIB=$ranlibPosix",
            "-DCMAKE_PREFIX_PATH=$depsPosix",
            "-DOPENSSL_ROOT_DIR=$depsPosix",
            "-DOPENSSL_USE_STATIC_LIBS=ON",
            "-DZLIB_ROOT=$depsPosix",
            "-DZLIB_INCLUDE_DIR=$depsPosix/include",
            "-DZLIB_LIBRARY=$depsPosix/lib/libz.a",
            "-DBoost_DIR=$depsPosix/lib/cmake/Boost-$boostVersion",
            "-DCMAKE_CXX_FLAGS=-fPIC -DWIN32_LEAN_AND_MEAN -D_WIN32_WINNT=0x0A00 -DNOMINMAX"
        )
        Invoke-Checked "cmake" @("--build", $i2pdBuild, "--target", "libi2pd", "-j", "$jobs")

        # 5. Static libi2pd_ffi.a
        Write-Host ">> [$platform] building static libi2pd_ffi.a" -ForegroundColor Cyan
        $ffiObj = Join-Path $workDir "i2pd_ffi.o"
        $ffiLib = Join-Path $outDir "libi2pd_ffi.a"
        Invoke-Checked $cxx @(
            "-O2", "-fPIC", "-std=c++23",
            "-DOPENSSL_SUPPRESS_DEPRECATED",
            "-Wall", "-Wextra", "-Wno-unused-parameter",
            "-DWIN32_LEAN_AND_MEAN", "-D_WIN32_WINNT=0x0A00", "-DNOMINMAX",
            "-I$depsPrefix\include",
            "-I$boostIncDir",
            "-I$i2pDir\i2pd\libi2pd",
            "-I$i2pDir\ffi",
            "-c", (Join-Path $i2pDir "ffi\i2pd_ffi.cpp"),
            "-o", $ffiObj
        )
        Invoke-Checked $ar @("rcs", $ffiLib, $ffiObj)
        Invoke-Checked $ranlib @($ffiLib)

        # 6. Collect self-contained static archives (+ static libstdc++.a / libwinpthread.a)
        Copy-Item -Force (Join-Path $i2pdBuild "libi2pd.a") (Join-Path $outDir "libi2pd.a")
        Copy-Item -Force $boostPoLib.FullName (Join-Path $outDir "libboost_program_options.a")
        Copy-Item -Force $sslLib (Join-Path $outDir "libssl.a")
        Copy-Item -Force $cryptoLib (Join-Path $outDir "libcrypto.a")
        Copy-Item -Force $zlibOutLib (Join-Path $outDir "libz.a")

        $libstdcxx = (& $cxx "-print-file-name=libstdc++.a").Trim()
        if ($libstdcxx -and (Test-Path $libstdcxx)) {
            Copy-Item -Force $libstdcxx (Join-Path $outDir "libstdc++.a")
        } else {
            throw "Could not locate static libstdc++.a via $cxx -print-file-name=libstdc++.a (got '$libstdcxx')"
        }
        $libwinpthread = (& $cxx "-print-file-name=libwinpthread.a").Trim()
        if ($libwinpthread -and (Test-Path $libwinpthread)) {
            Copy-Item -Force $libwinpthread (Join-Path $outDir "libpthread.a")
        } else {
            throw "Could not locate static libwinpthread.a via $cxx -print-file-name=libwinpthread.a (got '$libwinpthread')"
        }

        Write-Host ">> wrote archives to $outDir" -ForegroundColor Green

        $env:GOOS = $null
        $env:GOARCH = $null
        $env:CGO_ENABLED = $null
        $env:GOFLAGS = $null
        Invoke-Checked "go" @("run", "./tools/stamp")
    }
    finally {
        $env:PATH = $prevPath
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
    $i2pdLib = Join-Path $RepoRoot "network\i2p\lib\windows_$($ArchConfig.GoArch)\libi2pd_ffi.a"
    if (-not (Test-Path $i2pdLib)) {
        throw "Missing $i2pdLib. Build libi2pd first with: .\make.ps1 i2pd"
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

        $ldflags = "-s -w -extldflags '-static-libgcc -static-libstdc++ -Wl,-Bstatic -lpthread -Wl,-Bdynamic' -X github.com/bounce-chat/bounce/chat.buildRevision=$rev -X github.com/bounce-chat/bounce/chat.buildModified=$mod"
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
    $oqsLib = Join-Path $RepoRoot "encryption\oqs\lib\windows_$($ArchConfig.GoArch)\liboqs.a"
    if (-not (Test-Path $oqsLib)) {
        throw "Missing $oqsLib. Build liboqs first with: .\make.ps1 oqs"
    }
    $i2pdLib = Join-Path $RepoRoot "network\i2p\lib\windows_$($ArchConfig.GoArch)\libi2pd_ffi.a"
    if (-not (Test-Path $i2pdLib)) {
        throw "Missing $i2pdLib. Build libi2pd first with: .\make.ps1 i2pd"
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
        Write-Host "  i2pd     Build network/i2p static libraries (libi2pd.a, libi2pd_ffi.a, OpenSSL, Boost, zlib) and stamp them"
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
    "i2pd"    { Invoke-I2PD }
    "bind"    { Invoke-Bind }
    "test"    { Invoke-Test }
    "build"   { Invoke-Build }
    "run"     { Invoke-Run }
    "release" { Invoke-Release }
    "fyne"    { Invoke-Fyne }
    "clean"   { Invoke-Clean }
}
