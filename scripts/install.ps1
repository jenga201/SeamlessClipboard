# Installs Seamless Clipboard for this user. release.sh fills in the values.
& {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue' # the progress bar makes the download slow
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor 3072 # TLS 1.2
    $version = '@VERSION@'
    $sha256 = '@SHA256@'
    $file = Join-Path ([IO.Path]::GetTempPath()) "seamless-clipboard-$version.exe"
    try {
        Invoke-WebRequest -UseBasicParsing "@URL@/download/v$version/seamless-clipboard-windows-amd64.exe" -OutFile $file
        if ((Get-FileHash $file -Algorithm SHA256).Hash -ne $sha256) { throw 'The download is damaged. Try again.' }
        # Not -Wait: that also waits for the program that goes on in the background.
        $p = Start-Process $file install -PassThru -NoNewWindow
        $null = $p.Handle # without this, there is no exit code
        $p.WaitForExit()
        if ($p.ExitCode -ne 0) { throw 'The installation failed.' }
    } finally {
        Remove-Item $file -ErrorAction SilentlyContinue
    }
}
