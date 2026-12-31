# Run from a Windows host that can reach both services. Test bucket only.
[CmdletBinding()]
param(
    [string]$Server = '127.0.0.1',
    [string]$InternalServer = $Server,
    [string]$MediaServer = $Server,
    [ValidateRange(1,65535)][int]$MediaPort = 18200,
    [string]$Bucket = 'temp'
)

$ErrorActionPreference = 'Stop'

function Assert-ServicePort([string]$Name, [int]$Port) {
    $tcp = [Net.Sockets.TcpClient]::new()
    try {
        $connect = $tcp.ConnectAsync($Name, $Port)
        if (-not $connect.Wait(3000)) { throw 'connection timed out' }
    } catch {
        throw "Cannot connect to ${Name}:$Port - $($_.Exception.GetBaseException().Message)"
    } finally {
        $tcp.Dispose()
    }
}

function Read-TestCredential([string]$Bucket, [string]$Label) {
    $value = Read-Host "$Bucket $Label" -AsSecureString
    try {
        if ($value.Length -eq 0) { throw "Missing $Label for $Bucket" }
        return [Net.NetworkCredential]::new('', $value).Password
    } finally {
        $value.Dispose()
    }
}

Assert-ServicePort $Server 8333
if ($InternalServer -ne $Server) { Assert-ServicePort $InternalServer 8333 }
Assert-ServicePort $MediaServer $MediaPort

$settings = @{
    S3_ENDPOINT = "http://${Server}:8333"
    S3_INTERNAL_ENDPOINT = "http://${InternalServer}:8333"
    S3_BUCKET = $Bucket
    S3_REGION = 'us-east-1'
    MEDIA_SERVICE_URL = "http://${MediaServer}:$MediaPort"
    CS_INTEGRATION = '1'
}
# Require explicit test identity. Never inherit production S3 credentials.
$settings.S3_ACCESS_KEY = Read-TestCredential $Bucket 'Access Key'
$settings.S3_SECRET_KEY = Read-TestCredential $Bucket 'Secret Key'

$previous = @{}
Push-Location (Split-Path -Parent $PSScriptRoot)
try {
    foreach ($key in $settings.Keys) {
        $previous[$key] = [Environment]::GetEnvironmentVariable($key, 'Process')
        [Environment]::SetEnvironmentVariable($key, $settings[$key], 'Process')
    }
    go test ./internal/httpapi -run '^TestS3Media$' -count=1 -v
    if ($LASTEXITCODE -ne 0) { throw "TestS3Media failed (exit $LASTEXITCODE)" }
} finally {
    foreach ($key in $previous.Keys) {
        [Environment]::SetEnvironmentVariable($key, $previous[$key], 'Process')
    }
    $settings.Clear()
    Pop-Location
}
