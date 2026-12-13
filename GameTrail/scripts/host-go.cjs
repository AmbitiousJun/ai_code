const {spawn} = require('node:child_process');
const os = process.platform === 'win32' ? 'windows' : process.platform;
const arch = {x64:'amd64', arm64:'arm64', ia32:'386'}[process.arch];
if (!arch || !['windows','darwin','linux'].includes(os)) throw Error('不支持的本机平台');
const args = process.argv.slice(2);
if (args[0] === 'dev:mcp') {
  if (!['windows','darwin'].includes(os)) throw Error('桌面调试需要 macOS 或 Windows');
  for (const [key, value] of Object.entries({WAILS_MCP_HOST:'127.0.0.1', WAILS_MCP_PORT:'19307'})) {
    if (process.env[key] && process.env[key] !== value) throw Error(key + ' 应为 ' + value);
    process.env[key] = value;
  }
  process.env.GAMETRAIL_DATA = require('node:path').resolve('.runtime/mcp');
  process.env.PLAYWRIGHT_BROWSERS_PATH ||= '0';
  args.splice(0, args.length, 'run', '-tags', 'purego,mcp', '.');
  console.log('GameTrail MCP http://127.0.0.1:19307/mcp (main)');
}
const child = spawn('go', args, {stdio:'inherit', env:{...process.env, GOOS:os, GOARCH:arch, CGO_ENABLED:'0'}});
child.on('error', error => {console.error(error.message); process.exitCode=1;});
child.on('exit', (code, signal) => {process.exitCode = code ?? (signal ? 1 : 0);});
for (const signal of ['SIGINT','SIGTERM']) process.on(signal, () => child.kill(signal));
