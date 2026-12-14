// Minimal ANSI SGR parser: enough for test runners and build tools (bold,
// dim, 16 colors). Colors map to DESIGN.md roles, not raw terminal colors.

export interface Span {
  text: string;
  cls: string;
}

const FG: Record<number, string> = {
  30: "a-dim", 90: "a-dim",
  31: "a-red", 91: "a-red",
  32: "a-green", 92: "a-green",
  33: "a-yellow", 93: "a-yellow",
  34: "a-blue", 94: "a-blue",
  35: "a-magenta", 95: "a-magenta",
  36: "a-blue", 96: "a-blue",
  37: "", 97: "",
};

// eslint-disable-next-line no-control-regex
const SGR = /\x1b\[([0-9;]*)m/g;
// eslint-disable-next-line no-control-regex
const OTHER = /\x1b\[[0-9;?]*[A-Za-ln-z]|\r/g;

export function parseAnsi(line: string): Span[] {
  const out: Span[] = [];
  let bold = false;
  let dim = false;
  let fg = "";
  let last = 0;
  const clean = line.replace(OTHER, "");
  const cls = () => [bold && "a-bold", dim && "a-dim", fg].filter(Boolean).join(" ");
  for (const m of clean.matchAll(SGR)) {
    if (m.index! > last) out.push({ text: clean.slice(last, m.index), cls: cls() });
    last = m.index! + m[0].length;
    const codes = m[1] === "" ? [0] : m[1].split(";").map(Number);
    for (const c of codes) {
      if (c === 0) [bold, dim, fg] = [false, false, ""];
      else if (c === 1) bold = true;
      else if (c === 2) dim = true;
      else if (c === 22) [bold, dim] = [false, false];
      else if (c === 39) fg = "";
      else if (c in FG) fg = FG[c];
    }
  }
  if (last < clean.length) out.push({ text: clean.slice(last), cls: cls() });
  return out;
}

/** Remora's own system lines are dimmed "[remora] ..." lines. */
export function isSystemLine(line: string) {
  return line.includes("[remora] ");
}
