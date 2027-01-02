@echo off
setlocal

echo [Omarchy] Configuring RemoteApp and browser policies...
reg import "%~dp0remoteapp.reg"
if errorlevel 1 (
  echo [Omarchy] Failed to import remoteapp.reg
  exit /b 1
)

echo [Omarchy] Disabling AC sleep and monitor timeouts for media playback...
powercfg /change standby-timeout-ac 0
powercfg /change monitor-timeout-ac 0

if exist "C:\OEM" echo ready> "C:\OEM\omarchy-ready.txt"
echo [Omarchy] Done.
exit /b 0
