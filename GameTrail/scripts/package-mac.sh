#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
test "$(uname -s)" = Darwin
node_bin="${GAMETRAIL_NODE:-$(command -v node)}"
"$node_bin" -e 'if(Number(process.versions.node.split(".")[0])<24) throw Error("需要 Node 24+")'
export PLAYWRIGHT_BROWSERS_PATH=0
"$node_bin" node_modules/playwright/cli.js install chromium webkit
build_dir=$(mktemp -d)
trap 'rm -rf "$build_dir"' EXIT
volume="$build_dir/volume"
app="$volume/GameTrail.app"
resources="$app/Contents/Resources"
mkdir -p "$app/Contents/MacOS" "$resources/native" dist
cp "$node_bin" "$resources/node"
version=$("$node_bin" -p 'require("./package.json").version')
cp -R src ui package.json node_modules "$resources/"
swiftc -module-cache-path "$build_dir/swift-cache" -O native/vision.swift -o "$resources/native/vision"
CGO_ENABLED=0 GOOS=darwin GOARCH="$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')" go build -trimpath -tags purego -ldflags "-s -w -X main.version=$version" -o "$app/Contents/MacOS/GameTrail" .
cp native/GameTrail.icns "$resources/"
cat > "$app/Contents/Info.plist" <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>local.gametrail.workbench</string>
<key>CFBundleName</key><string>GameTrail</string>
<key>CFBundleExecutable</key><string>GameTrail</string>
<key>NSHighResolutionCapable</key><true/>
<key>CFBundleIconFile</key><string>GameTrail.icns</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>CFBundleShortVersionString</key><string>$version</string>
<key>CFBundleVersion</key><string>25</string>
</dict></plist>
PLIST
codesign --force --sign - --timestamp=none "$app"
codesign --verify --deep --strict "$app"
ln -s /Applications "$volume/Applications"
image="GameTrail-$version-macOS-$(uname -m).dmg"
hdiutil create -volname GameTrail -srcfolder "$volume" -fs HFS+ -format UDZO "$build_dir/$image"
hdiutil verify "$build_dir/$image"
mv -f "$build_dir/$image" "dist/$image"
echo "Created dist/$image"
