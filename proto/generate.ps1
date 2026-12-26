# Regenerates rpc/ from the .proto files. Run it after changing one:
#   powershell -ExecutionPolicy Bypass -File proto/generate.ps1
# The tools are downloaded once into .tools/ (gitignored), which is safe to delete.
$ErrorActionPreference = 'Stop'
$root = Split-Path $PSScriptRoot -Parent
$tools = Join-Path $root '.tools'
$protocVersion = '37.1'
$protocHash = '45C8BA4BD45CEE831504DA9A1BD410E5C50E3A48BF658553DE5586071E7640C0'

$protoc = Join-Path $tools "protoc-$protocVersion/bin/protoc.exe"
if (-not (Test-Path $protoc)) {
    New-Item -ItemType Directory -Force $tools | Out-Null
    $zip = Join-Path $tools 'protoc.zip'
    $ProgressPreference = 'SilentlyContinue'
    Invoke-WebRequest -UseBasicParsing -OutFile $zip "https://github.com/protocolbuffers/protobuf/releases/download/v$protocVersion/protoc-$protocVersion-win64.zip"
    if ((Get-FileHash $zip -Algorithm SHA256).Hash -ne $protocHash) { throw 'protoc download does not match its checksum' }
    Expand-Archive $zip (Join-Path $tools "protoc-$protocVersion") -Force
    Remove-Item $zip
}

$env:GOBIN = Join-Path $tools 'bin'
Push-Location $root
try {
    go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
    if ($LASTEXITCODE) { throw 'installing protoc-gen-go failed' }
    go install github.com/twitchtv/twirp/protoc-gen-twirp@v8.1.3
    if ($LASTEXITCODE) { throw 'installing protoc-gen-twirp failed' }
    $env:PATH = "$env:GOBIN;$env:PATH"
    # Twirp's generator takes one Go package per run.
    foreach ($file in 'hype.proto', 'clipper.proto', 'ingest.proto', 'dashboard.proto') {
        & $protoc --proto_path=proto --go_out=. --go_opt=module=github.com/AbiPatti/hype-clip --twirp_out=. --twirp_opt=module=github.com/AbiPatti/hype-clip $file
        if ($LASTEXITCODE) { throw "protoc failed on $file" }
    }
}
finally { Pop-Location }
Write-Host 'rpc/ is up to date'
