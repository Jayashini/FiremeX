# FiremeX Windows PowerShell Stop Script
$Root = $PSScriptRoot

Write-Host "========================================" -ForegroundColor Cyan
Write-Host "         Stopping FiremeX (Windows)     " -ForegroundColor Cyan
Write-Host "========================================" -ForegroundColor Cyan

# Stop node/vite, go backend, python model processes listening on ports
$ports = @(5173, 8080, 8100)
foreach ($port in $ports) {
    try {
        $netstat = Get-NetTCPConnection -LocalPort $port -State Listen -ErrorAction SilentlyContinue
        if ($netstat) {
            foreach ($conn in $netstat) {
                $processId = $conn.OwningProcess
                $proc = Get-Process -Id $processId -ErrorAction SilentlyContinue
                if ($proc) {
                    Write-Host "Stopping process $($proc.ProcessName) (PID: $processId) on port $port..." -ForegroundColor Yellow
                    Stop-Process -Id $processId -Force -ErrorAction SilentlyContinue
                }
            }
        }
    } catch {}
}

Write-Host "Stopping Docker containers (PostgreSQL & Home Assistant)..." -ForegroundColor Yellow
docker compose stop

Write-Host "`nFiremeX has been stopped." -ForegroundColor Green
