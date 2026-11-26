# Installs rapt on Windows from GitHub Releases into %USERPROFILE%\.local\bin. No admin rights.
#
#   powershell -c "irm https://raw.githubusercontent.com/kubilaygulacdi/rapt/main/install.ps1 | iex"
#
# $env:RAPT_VERSION = 'v0.1.0' installs that release instead of the latest.
# $env:RAPT_DOWNLOAD_BASE replaces https://github.com/kubilaygulacdi/rapt/releases (for tests).

# A script block, so nothing here changes the session that runs it.
& {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue' # the progress bar slows Invoke-WebRequest down

    if ($env:OS -ne 'Windows_NT') { throw 'rapt install: this script is for Windows; on Linux and macOS use install.sh' }
    $arch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
    switch ($arch) {
        'AMD64' { $arch = 'amd64' }
        'ARM64' { $arch = 'arm64' }
        default { throw "rapt install: unsupported CPU: $arch (rapt is built for amd64 and arm64)" }
    }

    $base = if ($env:RAPT_DOWNLOAD_BASE) { $env:RAPT_DOWNLOAD_BASE } else { 'https://github.com/kubilaygulacdi/rapt/releases' }
    $url = if ($env:RAPT_VERSION) { "$base/download/v$($env:RAPT_VERSION.TrimStart('v'))" } else { "$base/latest/download" }
    $zip = "rapt_windows_$arch.zip"
    $dir = Join-Path $env:USERPROFILE '.local\bin'
    $exe = Join-Path $dir 'rapt.exe'

    $tmp = Join-Path ([IO.Path]::GetTempPath()) "rapt-install-$([guid]::NewGuid())"
    New-Item -ItemType Directory $tmp | Out-Null
    try {
        foreach ($file in $zip, 'checksums.txt') {
            try { Invoke-WebRequest -UseBasicParsing "$url/$file" -OutFile (Join-Path $tmp $file) }
            catch { throw "rapt install: download failed: $url/$file ($($_.Exception.Message))" }
        }
        $want = Get-Content (Join-Path $tmp 'checksums.txt') |
            ForEach-Object { $hash, $name = -split $_; if ($name -eq $zip) { $hash } }
        $got = (Get-FileHash (Join-Path $tmp $zip) -Algorithm SHA256).Hash
        if (-not $want -or $got -ne $want) { throw "rapt install: $zip does not match checksums.txt; nothing was installed" }

        Expand-Archive (Join-Path $tmp $zip) (Join-Path $tmp 'out')
        New-Item -ItemType Directory -Force $dir | Out-Null
        # A running rapt.exe can't be overwritten, but it can be renamed out of the way;
        # rapt.exe.old stays only while the old one still runs.
        Remove-Item "$exe.old" -Force -ErrorAction SilentlyContinue
        if (Test-Path $exe) { Move-Item $exe "$exe.old" -Force }
        Copy-Item (Join-Path $tmp 'out\rapt.exe') $exe
        Remove-Item "$exe.old" -Force -ErrorAction SilentlyContinue
    } finally {
        Remove-Item $tmp -Recurse -Force -ErrorAction SilentlyContinue
    }
    try { $version = & $exe version } catch { throw "rapt install: installed $exe, but Windows does not run it: $($_.Exception.Message)" }
    if ($LASTEXITCODE) { throw "rapt install: installed $exe, but it does not run" }
    Write-Host "Installed $version to $exe"

    # Add the folder to the user PATH (no admin rights needed). Read and write the raw
    # registry value, so entries like %USERPROFILE%\... stay as they are.
    $key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey('Environment')
    $path = [string]$key.GetValue('Path', '', 'DoNotExpandEnvironmentNames')
    $entries = $path -split ';' | ForEach-Object { [Environment]::ExpandEnvironmentVariables($_).TrimEnd('\') }
    if ($entries -notcontains $dir) {
        $key.SetValue('Path', ((@($path.TrimEnd(';'), $dir) -ne '') -join ';'), 'ExpandString')
        # Setting a variable through .NET tells Windows the environment changed, so new terminals get the PATH.
        [Environment]::SetEnvironmentVariable('RAPT_INSTALL', '1', 'User')
        [Environment]::SetEnvironmentVariable('RAPT_INSTALL', $null, 'User')
        Write-Host "Added $dir to your PATH. Open a new terminal to use rapt."
    } elseif (($env:Path -split ';' | ForEach-Object { $_.TrimEnd('\') }) -notcontains $dir) {
        Write-Host "Open a new terminal to use rapt."
    }
    $key.Close()

    # With Claude Code, rapt setup adds rapt's MCP server and /rapt; /rapt asks for the rest.
    Write-Host ''
    if (-not [Console]::IsOutputRedirected -and [Environment]::UserInteractive -and (Get-Command claude -ErrorAction SilentlyContinue)) {
        # Reset the exit code globally: a bare $LASTEXITCODE here would be a
        # local of this script block, hiding rapt setup's.
        $global:LASTEXITCODE = 0
        $failed = "rapt setup did not finish; run 'rapt setup' to try again."
        try {
            & $exe setup
            if ($global:LASTEXITCODE) { Write-Host $failed }
        } catch {
            Write-Host "$failed ($_)"
        }
    } else {
        Write-Host "Using Claude Code? Run 'rapt setup', then type /rapt in a new Claude session."
    }
}
