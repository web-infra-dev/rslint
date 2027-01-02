#!/usr/bin/env zx
import fs from 'fs';
import { $, argv } from 'zx';

$.verbose = true;

// build binary for following platforms
// #   darwin/amd64
// #   darwin/arm64
// #   linux/amd64
// #   linux/arm64
// #   windows/amd64
// #   windows/arm64

const platforms = [
  { os: 'darwin', arch: 'amd64', 'node-arch': 'x64' },
  { os: 'darwin', arch: 'arm64', 'node-arch': 'arm64' },
  { os: 'linux', arch: 'amd64', 'node-arch': 'x64' },
  { os: 'linux', arch: 'arm64', 'node-arch': 'arm64' },
  { os: 'windows', arch: 'amd64', 'node-arch': 'x64', 'node-os': 'win32' },
  { os: 'windows', arch: 'arm64', 'node-arch': 'arm64', 'node-os': 'win32' },
];

// Each platform package contains a Go executable and a native addon. Linux
// gnu/musl targets reuse GOOS/GOARCH with cgo disabled and share the build cache.
const rslintTargets = [
  { goos: 'darwin', goarch: 'amd64', dir: 'darwin-x64' },
  { goos: 'darwin', goarch: 'arm64', dir: 'darwin-arm64' },
  { goos: 'linux', goarch: 'amd64', dir: 'linux-x64-gnu' },
  { goos: 'linux', goarch: 'amd64', dir: 'linux-x64-musl' },
  { goos: 'linux', goarch: 'arm64', dir: 'linux-arm64-gnu' },
  { goos: 'linux', goarch: 'arm64', dir: 'linux-arm64-musl' },
  { goos: 'windows', goarch: 'amd64', dir: 'win32-x64-msvc' },
  { goos: 'windows', goarch: 'arm64', dir: 'win32-arm64-msvc' },
];

async function build_rslint() {
  for (const { goos, goarch, dir } of rslintTargets) {
    const ext = goos === 'windows' ? '.exe' : '';
    const buildEnvironment =
      goos === 'linux' ? { ...process.env, CGO_ENABLED: '0' } : process.env;
    fs.mkdirSync(`npm/rslint/${dir}`, { recursive: true });
    await $({
      env: buildEnvironment,
    })`GOOS=${goos} GOARCH=${goarch} go build -trimpath -gcflags=all=-dwarf=false -ldflags="-s -w" -o npm/rslint/${dir}/rslint${ext} ./cmd/rslint`;
  }
}

async function build_tsgo_server() {
  for (const platform of platforms) {
    const nodeOs = platform['node-os'] || platform.os;
    const nodeArch = platform['node-arch'];
    const outputDir = `npm/tsgo/${nodeOs}-${nodeArch}/lib`;
    const ext = platform.os === 'windows' ? '.exe' : '';
    const buildEnvironment =
      platform.os === 'linux'
        ? { ...process.env, CGO_ENABLED: '0' }
        : process.env;
    fs.mkdirSync(outputDir, { recursive: true });
    await $({
      env: buildEnvironment,
    })`GOOS=${platform.os} GOARCH=${platform.arch} go build -trimpath -gcflags=all=-dwarf=false -ldflags="-s -w" -o ${outputDir}/tsgo${ext} ./cmd/tsgo`;
  }
}

async function main() {
  const target = argv._[0];
  if (target === 'rslint') {
    await build_rslint();
  } else if (target === 'tsgo-server' || target === 'tsgo') {
    await build_tsgo_server();
  } else {
    throw new Error('Usage: zx scripts/build-npm.mjs <rslint|tsgo-server>');
  }
}

main();
