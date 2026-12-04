@echo off
setlocal
cd /d "%~dp0source"
set GOOS=windows
set GOARCH=amd64
set CGO_ENABLED=0
go build -trimpath -ldflags="-s -w -H windowsgui" -o "..\IrodoriLab-rebuilt.exe" .
if errorlevel 1 exit /b 1
echo Created IrodoriLab-rebuilt.exe. No model files are embedded.
