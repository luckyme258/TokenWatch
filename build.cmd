@echo off
setlocal
cd /d "%~dp0"

set "VERSION=dev"
for /f "usebackq tokens=*" %%i in (`git describe --tags --always --dirty 2^>nul`) do set "VERSION=%%i"

set CGO_ENABLED=0
go build -trimpath -ldflags "-s -w -X main.version=%VERSION%" -o tw.exe ./cmd/tw
if errorlevel 1 (
    echo build failed
    exit /b 1
)

echo built: tw.exe   version=%VERSION%
