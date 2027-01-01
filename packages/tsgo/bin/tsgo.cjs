#!/usr/bin/env node
const path = require('node:path');
const os = require('node:os');
const fs = require('node:fs');
function getBinPath() {
  const ext = process.platform === 'win32' ? '.exe' : '';
  const localBin = path.resolve(__dirname, `./tsgo${ext}`);
  if (fs.existsSync(localBin)) {
    return localBin;
  }
  const platformKey = `${process.platform}-${os.arch()}`;
  return require.resolve(`@rslint/tsgo-server-${platformKey}/lib/tsgo${ext}`);
}
function main() {
  const binPath = getBinPath();
  try {
    require('child_process').execFileSync(binPath, process.argv.slice(2), {
      stdio: 'inherit',
    });
  } catch (error) {
    // Preserve the exit code from the child process
    if (error.status != null) {
      process.exit(error.status);
    } else {
      console.error(`Failed to execute ${binPath}: ${error.message}`);
      process.exit(1);
    }
  }
}
main();
