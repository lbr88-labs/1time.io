// @vitest-environment node
import {spawnSync} from 'node:child_process';
import {mkdtempSync, rmSync, writeFileSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import {fileURLToPath} from 'node:url';
import {expect, it} from 'vitest';

const checkFile = fileURLToPath(new URL('../scripts/check-no-inline-scripts.mjs', import.meta.url));

function checkHtml(html) {
    const directory = mkdtempSync(join(tmpdir(), 'frontend-csp-'));
    try {
        const artifact = join(directory, 'index.html');
        writeFileSync(artifact, html);
        return spawnSync(process.execPath, [checkFile, artifact], {encoding: 'utf8'});
    } finally {
        rmSync(directory, {recursive: true, force: true});
    }
}

it('allows an external module script and modulepreload link', () => {
    const result = checkHtml('<script type="module" src="/assets/index.js"></script><link rel="modulepreload" href="/assets/vendor.js">');
    expect(result.status, result.stderr).toBe(0);
});

it.each([
    ['<script type="module">void 0</script>', 'inline script'],
    ['<script src="/assets/index.js">void 0</script>', 'inline script'],
    ['<button onClick="return false">Click</button>', 'inline event handler'],
    ['<template><button onclick="return false">Click</button></template>', 'inline event handler'],
    ['<a href="java&#x09;script:void 0">Click</a>', 'javascript: URL'],
])('rejects disallowed markup: %s', (html, reason) => {
    const result = checkHtml(html);
    expect(result.status).toBe(1);
    expect(result.stderr).toContain(reason);
});
