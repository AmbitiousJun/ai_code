const {spawn} = require('node:child_process');
const os = process.platform === 'win32' ? 'windows' : process.platform;
const arch = {x64:'amd64', arm64:'arm64', ia32:'386'}[process.arch];
if (!arch || !['windows','darwin','linux'].includes(os)) throw Error('不支持的本机平台');
const args = process.argv.slice(2);
const child = spawn('go', args, {stdio:'inherit', env:{...process.env, GOOS:os, GOARCH:arch, CGO_ENABLED:'0'}});
child.on('error', error => {console.error(error.message); process.exitCode=1;});
child.on('exit', (code, signal) => {process.exitCode = code ?? (signal ? 1 : 0);});
for (const signal of ['SIGINT','SIGTERM']) process.on(signal, () => child.kill(signal));
