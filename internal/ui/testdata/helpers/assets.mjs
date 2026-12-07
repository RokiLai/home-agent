import { readFileSync, readdirSync } from 'node:fs';
import { readFile, readdir } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const uiDir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..', '..');
const staticDir = path.join(uiDir, 'static');
const includeRe = /^[ \t]*<!--\s*@include\s+(templates\/[a-zA-Z0-9._/-]+)\s*-->[ \t]*\r?$/gm;
const importRe = /^[ \t]*@import\s+url\(["']?(\.\/css\/[a-zA-Z0-9._/-]+)["']?\);\s*\r?$/gm;

function trimSingleEOL(text) {
  return text.replace(/\r?\n$/, '');
}

export function readIndexHTMLSync() {
  const raw = readFileSync(path.join(staticDir, 'index.html'), 'utf8');
  return raw.replace(includeRe, (_, rel) => trimSingleEOL(readFileSync(path.join(uiDir, rel), 'utf8')));
}

export async function readIndexHTML() {
  const raw = await readFile(path.join(staticDir, 'index.html'), 'utf8');
  const matches = [...raw.matchAll(includeRe)];
  let out = raw;
  for (const m of matches) {
    const part = await readFile(path.join(uiDir, m[1]), 'utf8');
    out = out.replace(m[0], () => trimSingleEOL(part));
  }
  return out;
}

export function readStyleCSSSync() {
  const raw = readFileSync(path.join(staticDir, 'style.css'), 'utf8');
  return raw.replace(importRe, (_, rel) => trimSingleEOL(readFileSync(path.join(staticDir, rel.slice(2)), 'utf8')));
}

export async function readStyleCSS() {
  const raw = await readFile(path.join(staticDir, 'style.css'), 'utf8');
  const matches = [...raw.matchAll(importRe)];
  let out = raw;
  for (const m of matches) {
    const part = await readFile(path.join(staticDir, m[1].slice(2)), 'utf8');
    out = out.replace(m[0], () => trimSingleEOL(part));
  }
  return out;
}

export function readStaticDirJSSync(relDir) {
  const dir = path.join(staticDir, relDir);
  return readdirSync(dir)
    .filter(name => name.endsWith('.js'))
    .sort()
    .map(name => readFileSync(path.join(dir, name), 'utf8'))
    .join('\n');
}

export async function readSettingsBundle() {
  const names = (await readdir(path.join(staticDir, 'js')))
    .filter(name => name === 'settings.js' || name.startsWith('settings-'))
    .sort();
  const parts = await Promise.all(names.map(name => readFile(path.join(staticDir, 'js', name), 'utf8')));
  return parts.join('\n');
}
