// WCAG contrast for DESIGN.md color pairs (OKLCH -> sRGB).
import { readFileSync } from "node:fs";
const css = readFileSync(new URL("../src/styles/tokens.css", import.meta.url), "utf8");
const tok = Object.fromEntries([...css.matchAll(/--c-([\w-]+): oklch\(([\d.]+)% ([\d.]+) ([\d.]+)\)/g)].map(m => [m[1], [m[2]/100, +m[3], +m[4]]]));
function toRGB([L, C, H]) {
  const a = C * Math.cos(H * Math.PI / 180), b = C * Math.sin(H * Math.PI / 180);
  const l_ = L + 0.3963377774*a + 0.2158037573*b, m_ = L - 0.1055613458*a - 0.0638541728*b, s_ = L - 0.0894841775*a - 1.2914855480*b;
  const l = l_**3, m = m_**3, s = s_**3;
  return [4.0767416621*l - 3.3077115913*m + 0.2309699292*s, -1.2684380046*l + 2.6097574011*m - 0.3413193965*s, -0.0041960863*l - 0.7034186147*m + 1.7076147010*s].map(v => Math.min(1, Math.max(0, v)));
}
const lum = c => { const [r,g,b] = toRGB(c); return 0.2126*r + 0.7152*g + 0.0722*b; }; // linear already
const cr = (a, b) => { const [x, y] = [lum(tok[a]), lum(tok[b])].sort((p, q) => q - p); return (x + 0.05) / (y + 0.05); };
const pairs = [["ink","bg",4.5],["ink-muted","bg",4.5],["ink-muted","surface",4.5],["ink-faint","bg",3],["ink-faint","surface",3],["ink-contrast","ink",4.5],["marker-strong","bg",4.5],["failed","bg",4.5],["success","bg",4.5],["running","bg",4.5],["blocked-ink","bg",4.5],["blocked-ink","blocked-tint",4.5],["ink","marker-tint",4.5],["ink","failed-tint",4.5],["ink-muted","sunken",4.5],["marker","bg",3],["idle","bg",3]];
let failed = 0;
for (const [a, b, need] of pairs) { const r = cr(a, b); if (r < need) failed++; console.log(`${r >= need ? "ok  " : "FAIL"} ${a} on ${b}: ${r.toFixed(2)} (need ${need})`); }
if (failed) process.exit(1);
