# Installs the Mobile Next command line on Windows:
#
#   irm https://raw.githubusercontent.com/mobile-next/mobilenext-cli/main/install.ps1 | iex
#
# Or from another shell, where a new terminal is needed before it is in PATH:
#
#   powershell -ExecutionPolicy Bypass -Command "irm https://raw.githubusercontent.com/mobile-next/mobilenext-cli/main/install.ps1 | iex"
#
# Environment:
#   MOBILENEXT_VERSION         version to install, such as 1.2.3 (default: the latest)
#   MOBILENEXT_INSTALL_DIR     where to put it (default: %LOCALAPPDATA%\mobilenext\bin)
#   MOBILENEXT_NO_MODIFY_PATH  set to 1 to leave your PATH alone
#   MOBILENEXT_RELEASES_URL    where the releases are, for tests and mirrors

# A block of its own, as iex runs this in the session of the caller.
& {
    $ErrorActionPreference = 'Stop'
    # Windows PowerShell downloads many times slower while it draws a progress bar.
    $ProgressPreference = 'SilentlyContinue'

    function Install-Mobilenext {
        if ($env:OS -ne 'Windows_NT') { throw 'This script is for Windows. On macOS and Linux, use install.sh.' }

        $releases = if ($env:MOBILENEXT_RELEASES_URL) { $env:MOBILENEXT_RELEASES_URL } else { 'https://github.com/mobile-next/mobilenext-cli/releases' }

        # A 32-bit PowerShell names the real processor in the second variable.
        $processor = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
        $arch = switch ($processor) {
            'AMD64' { 'amd64' }
            'ARM64' { 'arm64' }
            default { throw "There is no build for $processor." }
        }

        $version = $env:MOBILENEXT_VERSION
        if (-not $version) {
            # The latest release is where this address redirects to. Unlike the API, it has no rate limit.
            $request = [Net.WebRequest]::Create("$releases/latest")
            $request.Method = 'HEAD'
            $request.AllowAutoRedirect = $false
            $response = $request.GetResponse()
            $version = "$($response.Headers['Location'])".Split('/')[-1]
            $response.Close()
        }
        $version = $version -replace '^v', ''
        if ($version -notmatch '\A[0-9]+\.[0-9]+\.[0-9]+\z') { throw "`"$version`" is not a version." }

        $dir = if ($env:MOBILENEXT_INSTALL_DIR) { $env:MOBILENEXT_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'mobilenext\bin' }
        # A relative path is meant from the folder of PowerShell, which .NET does not know about.
        $dir = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($dir)
        if ($dir.Contains(';')) { throw "$dir cannot be in PATH, because of the semicolon in its name." }
        $target = [IO.Path]::Combine($dir, 'mobilenext.exe')
        if ([IO.Directory]::Exists($target)) { throw "$target is a folder; nothing was installed." }

        $name = "mobilenext-$version-windows-$arch.zip"
        $temp = [IO.Path]::Combine([IO.Path]::GetTempPath(), "mobilenext-$([guid]::NewGuid())")
        $staged = [IO.Path]::Combine($dir, ".mobilenext-$([guid]::NewGuid()).exe")
        [void][IO.Directory]::CreateDirectory($temp)
        try {
            Write-Host "Downloading mobilenext $version for Windows $arch..."
            $zip = [IO.Path]::Combine($temp, $name)
            $list = [IO.Path]::Combine($temp, 'checksums.txt')
            Invoke-WebRequest "$releases/download/v$version/checksums.txt" -OutFile $list -UseBasicParsing
            Invoke-WebRequest "$releases/download/v$version/$name" -OutFile $zip -UseBasicParsing

            $want = foreach ($line in [IO.File]::ReadAllLines($list)) {
                $sum, $file = $line -split '\s+', 2
                if ($file -eq $name) { $sum }
            }
            if (-not $want) { throw "checksums.txt does not list $name; nothing was installed." }
            # Not Get-FileHash: Windows PowerShell cannot load it when PowerShell 7 started it.
            $sha256 = [Security.Cryptography.SHA256]::Create()
            $got = [BitConverter]::ToString($sha256.ComputeHash([IO.File]::ReadAllBytes($zip))).Replace('-', '')
            if ($got -ne $want) { throw "$name does not match its checksum; nothing was installed." }

            Add-Type -AssemblyName System.IO.Compression.FileSystem
            [IO.Compression.ZipFile]::ExtractToDirectory($zip, [IO.Path]::Combine($temp, 'out'))
            [void][IO.Directory]::CreateDirectory($dir)
            [IO.File]::Copy([IO.Path]::Combine($temp, 'out', 'mobilenext.exe'), $staged)
            $said = & $staged --version
            if ($LASTEXITCODE -ne 0 -or "$said" -ne "mobilenext version $version") {
                throw 'The download does not run on this machine; nothing was installed.'
            }

            # Windows does not replace or delete a program that runs, but it does rename one. The name
            # is one that "mobilenext upgrade" knows and deletes, as the next install does.
            $pattern = '\A\.mobilenext-old-[A-Z2-7]{26}(\.exe)?\z'
            foreach ($file in [IO.Directory]::GetFiles($dir)) {
                if ([IO.Path]::GetFileName($file) -cmatch $pattern) { try { [IO.File]::Delete($file) } catch { } }
            }
            if ([IO.File]::Exists($target)) {
                $letters = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'.ToCharArray()
                $random = -join (1..26 | ForEach-Object { Get-Random -InputObject $letters })
                $old = [IO.Path]::Combine($dir, ".mobilenext-old-$random.exe")
                [IO.File]::Move($target, $old)
                try { [IO.File]::Move($staged, $target) } catch { [IO.File]::Move($old, $target); throw }
                try { [IO.File]::Delete($old) } catch { }
            } else {
                [IO.File]::Move($staged, $target)
            }
            Write-Host "Installed $target"
        } finally {
            if ([IO.File]::Exists($staged)) { try { [IO.File]::Delete($staged) } catch { } }
            try { [IO.Directory]::Delete($temp, $true) } catch { }
        }

        if ($env:MOBILENEXT_NO_MODIFY_PATH -eq '1') {
            Write-Host "It is not added to your PATH."
        } else {
            # Through the registry, because [Environment] would write out variables such as %USERPROFILE%.
            $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
            try {
                $path = "$($key.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames))"
                $folders = $path.Split(';') | ForEach-Object { [Environment]::ExpandEnvironmentVariables($_).TrimEnd('\') }
                if ($folders -notcontains $dir.TrimEnd('\')) {
                    $path = if ($path) { "$dir;$path" } else { $dir }
                    $key.SetValue('Path', $path, [Microsoft.Win32.RegistryValueKind]::ExpandString)
                    # Setting any variable this way tells the running programs to read them again.
                    [Environment]::SetEnvironmentVariable('MOBILENEXT_PATH_CHANGED', $null, 'User')
                    Write-Host 'Added it to your PATH. Open a new terminal if this one does not find it.'
                }
            } finally {
                $key.Close()
            }
            # A new terminal has the PATH of the machine first, and then that of the user.
            $folders = foreach ($scope in 'Machine', 'User') { "$([Environment]::GetEnvironmentVariable('Path', $scope))".Split(';') }
            foreach ($folder in $folders | Where-Object { $_ }) {
                if ($folder.TrimEnd('\') -eq $dir.TrimEnd('\')) { break }
                $other = "$($folder.TrimEnd('\'))\mobilenext.exe"
                if ([IO.File]::Exists($other)) {
                    Write-Host "Warning: $other comes first in your PATH, so that one runs."
                    break
                }
            }
            if ($env:Path.Split(';') -notcontains $dir) { $env:Path = "$dir;$env:Path" }
        }
        Write-Host 'Next: mobilenext auth login'
    }

    # Older versions of Windows do not offer TLS 1.2 by themselves, and GitHub needs it. With 0,
    # Windows chooses, and knows better.
    $protocols = [Net.ServicePointManager]::SecurityProtocol
    if ([int]$protocols -ne 0) {
        [Net.ServicePointManager]::SecurityProtocol = $protocols -bor [Net.SecurityProtocolType]::Tls12
    }
    try { Install-Mobilenext } finally { [Net.ServicePointManager]::SecurityProtocol = $protocols }
}
