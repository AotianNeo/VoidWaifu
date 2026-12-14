@echo off
setlocal enabledelayedexpansion
cd /d "%~dp0"

set "BINARY=voidwaifu.exe"
set "STAMP_FILE=.voidwaifu-build.sha256"
set "FORCE_BUILD=%VOIDWAIFU_FORCE_BUILD%"
if "%FORCE_BUILD%"=="" set "FORCE_BUILD=0"

set "PASS_ARGS="
:parse_args
if "%~1"=="" goto after_args
if /I "%~1"=="--rebuild" (
    set "FORCE_BUILD=1"
) else if /I "%~1"=="--force-build" (
    set "FORCE_BUILD=1"
) else (
    set "PASS_ARGS=!PASS_ARGS! "%~1""
)
shift
goto parse_args
:after_args

powershell -NoProfile -ExecutionPolicy Bypass -Command ^
  "$ErrorActionPreference='Stop';" ^
  "$bin = '%BINARY%'; $stampFile = '%STAMP_FILE%'; $force = '%FORCE_BUILD%' -eq '1';" ^
  "function Hash-List($paths) {" ^
  "  $valid = $paths | Where-Object { Test-Path -LiteralPath $_ } | Sort-Object;" ^
  "  if (-not $valid) { return '' }" ^
  "  $lines = foreach ($p in $valid) { $h = (Get-FileHash -Algorithm SHA256 -LiteralPath $p).Hash.ToLowerInvariant(); \"$h  $p\" };" ^
  "  $bytes = [System.Text.Encoding]::UTF8.GetBytes(($lines -join \"`n\") + \"`n\");" ^
  "  $sha = [System.Security.Cryptography.SHA256]::Create();" ^
  "  ([System.BitConverter]::ToString($sha.ComputeHash($bytes)) -replace '-','').ToLowerInvariant()" ^
  "}" ^
  "$stamp = @{}; if (Test-Path $stampFile) { Get-Content $stampFile | ForEach-Object { if ($_ -match '^([^=]+)=(.*)$') { $stamp[$matches[1]] = $matches[2] } } };" ^
  "$webFiles = @('web/index.html','scripts/build-web.mjs');" ^
  "if (Test-Path 'web/src') { $webFiles += (Get-ChildItem -Recurse -File 'web/src' | Where-Object { $_.Extension -in '.js','.mjs','.css' } | ForEach-Object { $_.FullName }) };" ^
  "$webHash = Hash-List $webFiles;" ^
  "$distOk = (Test-Path 'web/dist/app.js') -and (Test-Path 'web/dist/app.css') -and (Test-Path 'web/dist/index.html');" ^
  "$needWeb = $force -or (-not $distOk) -or ($stamp.ContainsKey('web') -and $webHash -and ($webHash -ne $stamp['web']));" ^
  "if ($needWeb -and (Test-Path 'scripts/build-web.mjs') -and (Get-Command node -ErrorAction SilentlyContinue) -and (Test-Path 'node_modules/esbuild')) {" ^
  "  Write-Host 'Web UI sources changed — rebuilding embedded web UI...';" ^
  "  & node scripts/build-web.mjs; if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }" ^
  "}" ^
  "$goFiles = @('go.mod','go.sum','web/embed.go');" ^
  "foreach ($d in @('cmd','internal')) { if (Test-Path $d) { $goFiles += (Get-ChildItem -Recurse -File $d -Filter '*.go' | Where-Object { $_.Name -notlike '*_test.go' } | ForEach-Object { $_.FullName }) } };" ^
  "foreach ($d in @('web/dist','web/assets')) { if (Test-Path $d) { $goFiles += (Get-ChildItem -Recurse -File $d | Where-Object { $_.Name -notin '.DS_Store','Thumbs.db' } | ForEach-Object { $_.FullName }) } };" ^
  "$goHash = Hash-List $goFiles;" ^
  "$binExists = Test-Path -LiteralPath $bin;" ^
  "$needGo = $force -or (-not $binExists);" ^
  "if (-not $needGo) {" ^
  "  if ($stamp.ContainsKey('go')) { $needGo = ($goHash -and ($goHash -ne $stamp['go'])) }" ^
  "  else { $binTime = (Get-Item -LiteralPath $bin).LastWriteTimeUtc; $needGo = ($goFiles | Where-Object { (Test-Path -LiteralPath $_) -and ((Get-Item -LiteralPath $_).LastWriteTimeUtc -gt $binTime) }).Count -gt 0 }" ^
  "}" ^
  "if ($needGo) {" ^
  "  if (-not (Get-Command go -ErrorAction SilentlyContinue)) {" ^
  "    if (-not $binExists) { Write-Error 'Go toolchain not found in PATH and voidwaifu.exe does not exist.'; exit 1 }" ^
  "  } else {" ^
  "    Write-Host 'Building VoidWaifu native Go binary (CGO_ENABLED=0)...';" ^
  "    $env:CGO_ENABLED='0'; & go build -trimpath -ldflags='-s -w' -o $bin ./cmd/voidwaifu; if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }" ^
  "  }" ^
  "}" ^
  "if ((Test-Path -LiteralPath $bin) -and $goHash) { \"web=$webHash`ngo=$goHash\" | Set-Content -Encoding Ascii -NoNewline $stampFile }"
if errorlevel 1 exit /b %errorlevel%

"%BINARY%"%PASS_ARGS%
