#!/usr/bin/env node
/**
 * VoidWaifu Web UI Production Bundler.
 * Bundles web/src/main.js -> web/dist/app.js (minified ESM),
 * web/src/styles.css -> web/dist/app.css (minified CSS),
 * and copies web/index.html -> web/dist/index.html.
 * Prints raw and Brotli-compressed artifact sizes alongside build timing.
 */

import * as esbuild from 'esbuild';
import { createHash } from 'node:crypto';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { performance } from 'node:perf_hooks';
import { fileURLToPath } from 'node:url';
import { brotliCompressSync, constants as zlibConstants } from 'node:zlib';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const repoRoot = path.resolve(__dirname, '..');
const webRoot = path.join(repoRoot, 'web');
const srcDir = path.join(webRoot, 'src');
const distDir = path.join(webRoot, 'dist');

function formatKiB(bytes) {
  return `${(bytes / 1024).toFixed(2)} KiB (${bytes.toLocaleString('en-US')} B)`;
}

async function measureAsset(relName, absPath) {
  const raw = await readFile(absPath);
  const br = brotliCompressSync(raw, {
    params: {
      [zlibConstants.BROTLI_PARAM_QUALITY]: 6,
      [zlibConstants.BROTLI_PARAM_MODE]: zlibConstants.BROTLI_MODE_TEXT,
    },
  });
  return { name: relName, rawBytes: raw.length, brBytes: br.length };
}

async function main() {
  const started = performance.now();

  await mkdir(distDir, { recursive: true });

  await Promise.all([
    esbuild.build({
      entryPoints: [path.join(srcDir, 'main.js')],
      outfile: path.join(distDir, 'app.js'),
      bundle: true,
      format: 'esm',
      platform: 'browser',
      target: ['es2022'],
      minify: true,
      legalComments: 'none',
      charset: 'utf8',
    }),
    esbuild.build({
      entryPoints: [path.join(srcDir, 'styles.css')],
      outfile: path.join(distDir, 'app.css'),
      bundle: true,
      minify: true,
      legalComments: 'none',
      charset: 'utf8',
    }),
  ]);

  const [jsRaw, cssRaw, htmlTemplate] = await Promise.all([
    readFile(path.join(distDir, 'app.js')),
    readFile(path.join(distDir, 'app.css')),
    readFile(path.join(webRoot, 'index.html'), 'utf8'),
  ]);
  const jsHash = createHash('sha256').update(jsRaw).digest('hex').slice(0, 8);
  const cssHash = createHash('sha256').update(cssRaw).digest('hex').slice(0, 8);
  const bustedHtml = htmlTemplate
    .replace('href="/app.css"', `href="/app.css?v=${cssHash}"`)
    .replace('src="/app.js"', `src="/app.js?v=${jsHash}"`);
  await writeFile(path.join(distDir, 'index.html'), bustedHtml, 'utf8');

  const assets = await Promise.all([
    measureAsset('web/dist/app.js', path.join(distDir, 'app.js')),
    measureAsset('web/dist/app.css', path.join(distDir, 'app.css')),
    measureAsset('web/dist/index.html', path.join(distDir, 'index.html')),
  ]);

  const totalRaw = assets.reduce((sum, a) => sum + a.rawBytes, 0);
  const totalBr = assets.reduce((sum, a) => sum + a.brBytes, 0);
  const elapsedMs = (performance.now() - started).toFixed(1);

  console.log('VoidWaifu Web UI build complete:');
  for (const a of assets) {
    console.log(`  ${a.name.padEnd(22)} raw: ${formatKiB(a.rawBytes).padEnd(26)} br: ${formatKiB(a.brBytes)}`);
  }
  console.log(`  ${'TOTAL'.padEnd(22)} raw: ${formatKiB(totalRaw).padEnd(26)} br: ${formatKiB(totalBr)}`);
  console.log(`  Build time: ${elapsedMs} ms`);
}

main().catch((err) => {
  console.error('VoidWaifu Web UI build failed:', err);
  process.exitCode = 1;
});
