# bridge-down.ps1 — stop bridge and tunnel processes on the Windows laptop.
Get-CimInstance Win32_Process | Where-Object { $_.CommandLine -match "gopro-bridge\.py" -or ($_.CommandLine -match "ssh\.exe" -and $_.CommandLine -match "8790:127\.0\.0\.1:8790") } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
