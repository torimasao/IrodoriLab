@echo off
cd /d "%~dp0"
powershell.exe -NoProfile -ExecutionPolicy RemoteSigned -File "%~dp0Prepare-Isolated.ps1"
if errorlevel 1 echo Setup did not complete. Read the error above and README.md.
pause
