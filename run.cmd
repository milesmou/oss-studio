@echo off
setlocal

cd /d "%~dp0mygo"

where npm >nul 2>nul
if errorlevel 1 (
    echo [OSS Studio] Node.js was not found. Please install Node.js 22.6+.
    pause
    exit /b 1
)

where go >nul 2>nul
if errorlevel 1 (
    echo [OSS Studio] Go was not found in PATH. Please install Go 1.27+ or add it to PATH.
    pause
    exit /b 1
)

if not exist "node_modules" (
    echo [OSS Studio] Installing frontend dependencies...
    call npm install
    if errorlevel 1 (
        echo [OSS Studio] npm install failed.
        pause
        exit /b 1
    )
)

echo [OSS Studio] Starting MyGo development build...
call npm run dev
if errorlevel 1 (
    echo.
    echo [OSS Studio] Development build failed. Review the error message above.
    pause
    exit /b 1
)

endlocal
