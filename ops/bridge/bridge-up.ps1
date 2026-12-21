# bridge-up.ps1 — start Claude Bridge + SSH reverse tunnel on the Windows laptop.
# Runs in the background: web UI at http://127.0.0.1:8790 (and public via VPS :8791).
param(
  [string]$Token = "GoBridge2026Secret",
  [string]$VpsHost = "77.216.191.158",
  [int]$VpsPort = 22,
  [string]$KeyPath = "$env:USERPROFILE\.ssh\gopro_tunnel_key",
  [string]$Workspace = "D:\Claude Local"
)
$ErrorActionPreference = "Stop"
$here = Split-Path -Parent $MyInvocation.MyCommand.Path
$state = Join-Path $env:LOCALAPPDATA "gopro-bridge"
New-Item -ItemType Directory -Force $state | Out-Null
$bridgeLog = Join-Path $state "bridge.log"
$tunnelLog = Join-Path $state "tunnel.log"

# 1) bridge (python) — skip if already listening on 8790
$listening = $false
try { $c = New-Object Net.Sockets.TcpClient; $c.Connect("127.0.0.1", 8790); $listening = $c.Connected; $c.Dispose() } catch {}
if (-not $listening) {
  $py = (Get-Command python -ErrorAction SilentlyContinue).Source
  if (-not $py) { $py = "C:\Users\Lion\AppData\Local\Programs\Python\Python312\python.exe" }
  $bridge = Join-Path $here "gopro-bridge.py"
  $argLine = '"' + $bridge + '" --host 127.0.0.1 --port 8790 --token ' + $Token + ' --workspace "' + $Workspace + '"'
  Start-Process -FilePath $py -ArgumentList $argLine -WindowStyle Hidden -RedirectStandardOutput $bridgeLog -RedirectStandardError "$bridgeLog.err"
  Start-Sleep -Seconds 2
}

# 2) reverse tunnel via ssh.exe in a keep-alive loop
$ssh = "C:\Windows\System32\OpenSSH\ssh.exe"
$args = @("-i", $KeyPath, "-o", "StrictHostKeyChecking=no", "-o", "UserKnownHostsFile=NUL", "-o", "ExitOnForwardFailure=yes", "-o", "ServerAliveInterval=20", "-o", "ServerAliveCountMax=3", "-N", "-R", "127.0.0.1:8790:127.0.0.1:8790", "-p", "$VpsPort", "root@$VpsHost")
while ($true) {
  $p = Start-Process -FilePath $ssh -ArgumentList $args -WindowStyle Hidden -PassThru -RedirectStandardError $tunnelLog -RedirectStandardOutput "$tunnelLog.out"
  $p.WaitForExit()
  Start-Sleep -Seconds 3
}
