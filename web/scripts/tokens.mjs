// Generates src/styles/tokens.css from the YAML front matter of ../DESIGN.md.
// DESIGN.md is the single source of truth: components may only use these
// variables, never raw colors or ad-hoc sizes.
import { readFileSync, writeFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { parse } from "yaml";

const here = dirname(fileURLToPath(import.meta.url));
const src = readFileSync(resolve(here, "../../DESIGN.md"), "utf8");
const m = src.match(/^---\n([\s\S]*?)\n---/);
if (!m) throw new Error("DESIGN.md has no YAML front matter");
const t = parse(m[1]);

const lines = [];
const v = (name, value) => lines.push(`  --${name}: ${value};`);

for (const [k, val] of Object.entries(t.colors)) v(`c-${k}`, val);
v("font-ui", `"${t.typography.ui.family}", ui-sans-serif, system-ui, sans-serif`);
v("font-mono", `"${t.typography.mono.family}", ui-monospace, "SFMono-Regular", Menlo, Consolas, monospace`);
for (const [k, val] of Object.entries(t.typography.scale)) v(`fs-${k}`, val);
for (const [k, val] of Object.entries(t.typography["line-height"])) v(`lh-${k}`, val);
for (const [k, val] of Object.entries(t.typography.tracking)) v(`tr-${k}`, val);
t.spacing.forEach((px, i) => v(`s-${i}`, `${px}px`));
for (const [k, val] of Object.entries(t.radius)) v(`r-${k}`, val);
for (const [k, val] of Object.entries(t.shadow)) v(`shadow-${k}`, val);
for (const [k, val] of Object.entries(t.motion)) v(k === "ease-out" ? "ease-out" : `t-${k}`, val);
for (const [k, val] of Object.entries(t.layout)) v(`l-${k}`, val);

const out = `/* Generated from DESIGN.md by scripts/tokens.mjs — do not edit by hand. */\n:root {\n${lines.join("\n")}\n}\n`;
writeFileSync(resolve(here, "../src/styles/tokens.css"), out);
console.log(`tokens.css: ${lines.length} tokens`);
