param([switch]$Promote)
$ErrorActionPreference = 'Stop'
$root = Split-Path $PSScriptRoot
Set-Location -LiteralPath $root
$node = if ($env:GAMETRAIL_NODE) { $env:GAMETRAIL_NODE } else { (Get-Command node.exe).Source }
& $node -e "if(process.platform!=='win32'||process.arch!=='x64'||+process.versions.node.split('.')[0]<24) process.exit(1)"
if ($LASTEXITCODE) { throw 'Windows x64 Node 24+ required.' }
$env:PLAYWRIGHT_BROWSERS_PATH = '0'
& $node scripts/install-browsers.js --verify
if ($LASTEXITCODE) { throw 'Run npm run browsers first.' }
$env:GOOS='windows'
$env:GOARCH='amd64'
$env:CGO_ENABLED='0'
$build = Join-Path $root ('.runtime\go-build-' + [Guid]::NewGuid().ToString('N'))
$stage = Join-Path $build 'payload'
New-Item -ItemType Directory -Path $stage -Force | Out-Null
try {
 Copy-Item -LiteralPath $node -Destination (Join-Path $stage 'node.exe')
 foreach ($item in 'src','ui','package.json','package-lock.json','node_modules') { Copy-Item -LiteralPath $item -Destination $stage -Recurse -Force }
 $audio = New-Item -ItemType Directory -Path (Join-Path $stage 'native/windows-webkit') -Force
 Copy-Item -LiteralPath 'native/windows-webkit/audio-mute.exe' -Destination $audio.FullName
 Add-Type -AssemblyName System.IO.Compression.FileSystem
 $zip = Join-Path $build 'runtime.zip'
 [IO.Compression.ZipFile]::CreateFromDirectory($stage,$zip)
 $version = (Get-Content -LiteralPath package.json -Raw | ConvertFrom-Json).version
 $exe = Join-Path $build "GameTrail-$version.exe"
 $resources = Get-Content -LiteralPath native/winres.json -Raw | ConvertFrom-Json
 Copy-Item -LiteralPath native/GameTrail.ico -Destination (Join-Path $build 'GameTrail.ico')
 $resources.RT_GROUP_ICON.'#32512'.'0000' = 'GameTrail.ico'
 $resources.RT_VERSION.'#1'.'0000'.fixed.file_version = "$version.0"
 $resources.RT_VERSION.'#1'.'0000'.fixed.product_version = "$version.0"
 $resources.RT_VERSION.'#1'.'0000'.info.'0409'.FileVersion = $version
 $resources.RT_VERSION.'#1'.'0000'.info.'0409'.ProductVersion = $version
 $resourceFile = Join-Path $build 'winres.json'
 [IO.File]::WriteAllText($resourceFile, ($resources | ConvertTo-Json -Depth 20), (New-Object Text.UTF8Encoding($false)))
 & go build -trimpath -tags purego -ldflags "-H windowsgui -s -w -X main.version=$version" -o $exe .
 if ($LASTEXITCODE) { throw 'Go desktop build failed.' }
 & go run github.com/tc-hib/go-winres@v0.3.3 patch --in $resourceFile --no-backup --file-version $version --product-version $version $exe
 if ($LASTEXITCODE) { throw 'Windows icon/version resource patch failed.' }
 & go run github.com/tc-hib/go-winres@v0.3.3 extract --dir (Join-Path $build 'resources-check') $exe
 if ($LASTEXITCODE) { throw 'Windows resource extraction verification failed.' }
 & $node scripts/verify-win-resources.cjs (Join-Path $build 'resources-check') $version
 if ($LASTEXITCODE) { throw 'Windows icon/version resource contents differ.' }
 $output = [IO.File]::Open($exe,[IO.FileMode]::Append)
 try { $input = [IO.File]::OpenRead($zip); try {$input.CopyTo($output)} finally {$input.Dispose()} } finally {$output.Dispose()}
 $dest = New-Item -ItemType Directory -Path (Join-Path $root '.runtime/staging') -Force
 Copy-Item -LiteralPath $exe -Destination $dest.FullName -Force
 if ($Promote) { New-Item -ItemType Directory -Path dist -Force | Out-Null; Copy-Item -LiteralPath $exe -Destination dist -Force }
 Write-Output (Join-Path $dest.FullName "GameTrail-$version.exe")
} finally {
 $resolved = (Resolve-Path -LiteralPath $build).Path
 if ((Split-Path $resolved) -eq (Join-Path $root '.runtime')) { Remove-Item -LiteralPath $resolved -Recurse -Force }
}
