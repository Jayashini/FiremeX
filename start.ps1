# FiremeX Windows PowerShell Start Script
$ErrorActionPreference = "Stop"
$Root = $PSScriptRoot

Write-Host "========================================" -ForegroundColor Cyan
Write-Host "         Starting FiremeX (Windows)     " -ForegroundColor Cyan
Write-Host "========================================" -ForegroundColor Cyan

# 1. Check Docker
Write-Host "`n[1/4] Checking Docker Desktop..." -ForegroundColor Yellow
try {
    docker info > $null 2>&1
    if ($LASTEXITCODE -ne 0) {
        Write-Host "Docker is not running! Please start Docker Desktop and re-run this script." -ForegroundColor Red
        exit 1
    }
} catch {
    Write-Host "Docker is not installed or not in PATH! Please start Docker Desktop." -ForegroundColor Red
    exit 1
}

Write-Host "Starting Docker services (PostgreSQL & Home Assistant)..." -ForegroundColor Green
docker compose up -d

# 2. Check and Setup Python Model
Write-Host "`n[2/4] Setting up AI Model (firemex-model)..." -ForegroundColor Yellow
$VenvDir = Join-Path $Root "firemex-model\.venv"
$PythonExe = Join-Path $VenvDir "Scripts\python.exe"

if (-not (Test-Path $PythonExe)) {
    Write-Host "Creating Python virtual environment in firemex-model\.venv..." -ForegroundColor Gray
    # Prefer Python 3.12 or 3.9 via py launcher if available
    if (Get-Command py -ErrorAction SilentlyContinue) {
        py -3.12 -m venv $VenvDir 2>$null
        if (-not (Test-Path $PythonExe)) {
            py -3.9 -m venv $VenvDir 2>$null
        }
    }
    if (-not (Test-Path $PythonExe)) {
        python -m venv $VenvDir
    }

    if (-not (Test-Path $PythonExe)) {
        Write-Host "Failed to create Python virtual environment. Please ensure Python 3.9-3.12 is installed." -ForegroundColor Red
        exit 1
    }

    Write-Host "Installing Python dependencies (PyTorch CPU, FastAPI, Ultralytics)..." -ForegroundColor Gray
    & $PythonExe -m pip install --upgrade pip
    & $PythonExe -m pip install torch torchvision --index-url https://download.pytorch.org/whl/cpu
    & $PythonExe -m pip install -r (Join-Path $Root "firemex-model\requirements.txt")
}

# 3. Check and Setup Frontend dependencies
Write-Host "`n[3/4] Checking frontend dependencies..." -ForegroundColor Yellow
$FrontendNodeModules = Join-Path $Root "frontend\node_modules"
if (-not (Test-Path $FrontendNodeModules)) {
    Write-Host "Installing frontend node packages..." -ForegroundColor Gray
    npm --prefix (Join-Path $Root "frontend") install
}

# 4. Start services in separate terminal windows
Write-Host "`n[4/4] Launching services..." -ForegroundColor Yellow

# Launch AI Model
Write-Host "Starting AI Detection Service on port 8100..." -ForegroundColor Gray
Start-Process powershell -ArgumentList "-NoExit", "-Command", "Set-Location '$Root\firemex-model'; & '.\.venv\Scripts\python.exe' detect_service.py"

# Launch Backend
Write-Host "Starting Go Backend on port 8080..." -ForegroundColor Gray
Start-Process powershell -ArgumentList "-NoExit", "-Command", "Set-Location '$Root\backend'; go run main.go"

# Launch Frontend
Write-Host "Starting Frontend Dev Server on port 5173..." -ForegroundColor Gray
Start-Process powershell -ArgumentList "-NoExit", "-Command", "Set-Location '$Root\frontend'; npm run dev"

Write-Host "`n==================================================" -ForegroundColor Cyan
Write-Host "FiremeX is launching!" -ForegroundColor Green
Write-Host "Web Console: http://localhost:5173/FiremeX/login" -ForegroundColor Green
Write-Host "API Server:  http://localhost:8080" -ForegroundColor Gray
Write-Host "AI Service:  http://127.0.0.1:8100" -ForegroundColor Gray
Write-Host "==================================================" -ForegroundColor Cyan
