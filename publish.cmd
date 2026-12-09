@echo off
setlocal

cd /d "%~dp0mygo"
for %%I in ("%~dp0release") do set "RELEASE_DIR=%%~fI"

where npm >nul 2>nul
if errorlevel 1 (
    echo [OSS Studio] Node.js was not found. Please install Node.js 22.6+.
    exit /b 1
)

where go >nul 2>nul
if errorlevel 1 (
    echo [OSS Studio] Go was not found in PATH. Please install Go 1.27+ or add it to PATH.
    exit /b 1
)

if not exist "node_modules" (
    echo [OSS Studio] Installing frontend dependencies...
    call npm install
    if errorlevel 1 (
        echo [OSS Studio] npm install failed.
        exit /b 1
    )
)

echo [OSS Studio] Building Windows x64 release executable...
call npm run build -- -platform windows/amd64 -skip-installer
if errorlevel 1 (
    echo.
    echo [OSS Studio] Build failed. Review the error message above.
    exit /b 1
)

if not exist "%RELEASE_DIR%" mkdir "%RELEASE_DIR%"
copy /Y "build\windows-amd64\OSS Studio.exe" "%RELEASE_DIR%\OSS-Studio.exe" >nul
if errorlevel 1 (
    echo [OSS Studio] Copy failed.
    exit /b 1
)

echo.
echo [OSS Studio] Published to "%RELEASE_DIR%\OSS-Studio.exe"
echo [OSS Studio] Windows 10/11 requires the Microsoft Edge WebView2 Runtime.
endlocal
