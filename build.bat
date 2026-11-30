@echo off
rem Builds IPMIConsole.exe (windowed app) and IPMIConsole-debug.exe (same app as a
rem console program, for the command-line mode), then runs the tests.
setlocal
cd /d "%~dp0" || exit /b 1
where go >nul 2>nul
if errorlevel 1 (
  echo Go is not installed. Install it with:
  echo     winget install GoLang.Go
  echo then open a NEW terminal window and run build.bat again.
  pause
  exit /b 1
)
go version
rem Needs Go 1.26+; an older Go fetches the right toolchain automatically.
set GOTOOLCHAIN=auto
set CGO_ENABLED=0
set VERSION=0.2.0
echo Building IPMIConsole.exe ...
go build -trimpath -ldflags "-H=windowsgui -s -w -X main.version=%VERSION%" -o "%~dp0IPMIConsole.exe" ./cmd/beefkvm
if errorlevel 1 goto :fail
echo Building IPMIConsole-debug.exe ...
go build -trimpath -ldflags "-s -w -X main.version=%VERSION%-debug" -o "%~dp0IPMIConsole-debug.exe" ./cmd/beefkvm
if errorlevel 1 goto :fail
echo Running tests ...
go test ./cmd/beefkvm ./internal/...
echo.
echo Done: %~dp0IPMIConsole.exe
pause
exit /b 0
:fail
echo Build failed - see the messages above.
pause
exit /b 1
