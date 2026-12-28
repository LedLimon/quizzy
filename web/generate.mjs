import { execFileSync } from 'node:child_process';
import { existsSync } from 'node:fs';

const cwd = new URL('../contracts/', import.meta.url);
function npm(...args) {
  execFileSync(process.execPath, [process.env.npm_execpath, ...args], { cwd, stdio: 'inherit' });
}

// The generator has its own lockfile and TypeScript version.
if (!existsSync(new URL('node_modules/', cwd))) npm('ci', '--ignore-scripts');
npm('run', 'generate');
