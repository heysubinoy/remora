import { useEffect, useRef } from "react";
import { EditorState, StateEffect, StateField, RangeSetBuilder, type Extension } from "@codemirror/state";
import { EditorView, Decoration, type DecorationSet, keymap, lineNumbers, highlightActiveLineGutter, drawSelection } from "@codemirror/view";
import { defaultKeymap, history, historyKeymap, indentWithTab } from "@codemirror/commands";
import { HighlightStyle, syntaxHighlighting, indentUnit, bracketMatching } from "@codemirror/language";
import { yaml } from "@codemirror/lang-yaml";
import { tags as t } from "@lezer/highlight";
import type { Problem } from "../lib/api";

export interface LineRange {
  from: number; // 1-based, inclusive
  to: number;
}

interface Marks {
  linked: LineRange | null;
  flash: (LineRange & { id: number }) | null;
  problems: Problem[];
}

const setMarks = StateEffect.define<Marks>();

function buildDecos(state: EditorState, m: Marks): DecorationSet {
  const b = new RangeSetBuilder<Decoration>();
  const n = state.doc.lines;
  const byLine = new Map<number, string[]>();
  const titles = new Map<number, string>();
  const add = (line: number, cls: string) => {
    if (line < 1 || line > n) return;
    byLine.set(line, [...(byLine.get(line) ?? []), cls]);
  };
  if (m.linked) {
    for (let l = m.linked.from; l <= m.linked.to; l++) add(l, "cm-linked");
    add(m.linked.from, "cm-linked-first");
    add(m.linked.to, "cm-linked-last");
  }
  if (m.flash) for (let l = m.flash.from; l <= m.flash.to; l++) add(l, m.flash.id % 2 ? "cm-flash-a" : "cm-flash-b");
  for (const p of m.problems) {
    add(p.line, p.severity === "error" ? "cm-problem-error" : "cm-problem-warning");
    titles.set(p.line, [titles.get(p.line), p.message].filter(Boolean).join("\n"));
  }
  [...byLine.keys()]
    .sort((a, c) => a - c)
    .forEach((l) => {
      const line = state.doc.line(l);
      const attrs: Record<string, string> = { class: byLine.get(l)!.join(" ") };
      if (titles.has(l)) attrs.title = titles.get(l)!;
      b.add(line.from, line.from, Decoration.line({ attributes: attrs }));
    });
  return b.finish();
}

const marksField = StateField.define<{ marks: Marks; decos: DecorationSet }>({
  create: (s) => {
    const marks = { linked: null, flash: null, problems: [] };
    return { marks, decos: buildDecos(s, marks) };
  },
  update(v, tr) {
    let marks = v.marks;
    for (const e of tr.effects) if (e.is(setMarks)) marks = e.value;
    if (marks !== v.marks || tr.docChanged) return { marks, decos: buildDecos(tr.state, marks) };
    return v;
  },
  provide: (f) => EditorView.decorations.from(f, (v) => v.decos),
});

// Syntax colors are restrained: structure in ink, values muted, comments faint.
const highlight = HighlightStyle.define([
  { tag: [t.propertyName, t.definition(t.propertyName)], color: "var(--c-ink)", fontWeight: "700" },
  { tag: [t.string, t.special(t.string), t.content], color: "var(--c-ink-muted)" },
  { tag: [t.number, t.bool, t.null, t.atom], color: "var(--c-running)" },
  { tag: [t.comment, t.lineComment], color: "var(--c-ink-faint)", fontStyle: "italic" },
  { tag: [t.punctuation, t.separator, t.squareBracket, t.brace], color: "var(--c-ink-faint)" },
  { tag: [t.labelName, t.typeName, t.meta], color: "var(--c-blocked-ink)" },
]);

const theme = EditorView.theme({
  "&": { height: "100%", fontSize: "var(--fs-sm)", backgroundColor: "var(--c-sunken)", color: "var(--c-ink)" },
  ".cm-scroller": { fontFamily: "var(--font-mono)", lineHeight: "var(--lh-code)" },
  ".cm-content": { padding: "var(--s-4) 0", caretColor: "var(--c-marker)" },
  ".cm-gutters": { backgroundColor: "var(--c-sunken)", color: "var(--c-ink-faint)", border: "none", paddingLeft: "var(--s-2)" },
  ".cm-activeLineGutter": { backgroundColor: "transparent", color: "var(--c-ink)" },
  "&.cm-focused": { outline: "none" },
  "&.cm-focused .cm-cursor": { borderLeftColor: "var(--c-marker)", borderLeftWidth: "2px" },
  ".cm-selectionBackground, &.cm-focused .cm-selectionBackground, ::selection": { backgroundColor: "var(--c-marker-tint) !important" },
  ".cm-line": { padding: "0 var(--s-5) 0 var(--s-4)" },
  ".cm-matchingBracket": { backgroundColor: "var(--c-surface)", outline: "1px solid var(--c-line-strong)" },
});

interface Props {
  value: string;
  onChange: (text: string) => void;
  onCursorLine?: (line: number) => void;
  linked: LineRange | null;
  flash: (LineRange & { id: number }) | null;
  problems: Problem[];
  readOnly?: boolean;
  jump?: { line: number; id: number } | null;
}

export function YamlEditor(p: Props) {
  const host = useRef<HTMLDivElement>(null);
  const view = useRef<EditorView | null>(null);
  const cb = useRef(p);
  cb.current = p;
  const applying = useRef(false);

  useEffect(() => {
    const exts: Extension[] = [
      lineNumbers(),
      highlightActiveLineGutter(),
      history(),
      drawSelection(),
      bracketMatching(),
      indentUnit.of("  "),
      EditorState.tabSize.of(2),
      keymap.of([...defaultKeymap, ...historyKeymap, indentWithTab]),
      yaml(),
      syntaxHighlighting(highlight),
      theme,
      marksField,
      EditorView.lineWrapping,
      EditorState.readOnly.of(!!p.readOnly),
      EditorView.contentAttributes.of({ "aria-label": "remora.yml source" }),
      EditorView.updateListener.of((u) => {
        if (u.docChanged && !applying.current) cb.current.onChange(u.state.doc.toString());
        if (u.selectionSet || u.docChanged) {
          const line = u.state.doc.lineAt(u.state.selection.main.head).number;
          if (u.view.hasFocus) cb.current.onCursorLine?.(line);
        }
      }),
    ];
    const v = new EditorView({ state: EditorState.create({ doc: p.value, extensions: exts }), parent: host.current! });
    view.current = v;
    return () => v.destroy();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [p.readOnly]);

  // External text changes (graph edits, reloads): apply a minimal diff so the
  // cursor and scroll position survive.
  useEffect(() => {
    const v = view.current;
    if (!v) return;
    const cur = v.state.doc.toString();
    if (cur === p.value) return;
    let start = 0;
    while (start < cur.length && start < p.value.length && cur[start] === p.value[start]) start++;
    let endA = cur.length;
    let endB = p.value.length;
    while (endA > start && endB > start && cur[endA - 1] === p.value[endB - 1]) {
      endA--;
      endB--;
    }
    applying.current = true;
    v.dispatch({ changes: { from: start, to: endA, insert: p.value.slice(start, endB) } });
    applying.current = false;
  }, [p.value]);

  useEffect(() => {
    view.current?.dispatch({ effects: setMarks.of({ linked: p.linked, flash: p.flash, problems: p.problems }) });
  }, [p.linked, p.flash, p.problems]);

  // Scroll the linked range into view when it comes from the graph.
  useEffect(() => {
    const v = view.current;
    if (!v || !p.linked || v.hasFocus) return;
    const line = v.state.doc.line(Math.min(p.linked.from, v.state.doc.lines));
    v.dispatch({ effects: EditorView.scrollIntoView(line.from, { y: "nearest", yMargin: 48 }) });
  }, [p.linked]);

  useEffect(() => {
    const v = view.current;
    if (!v || !p.jump) return;
    const line = v.state.doc.line(Math.max(1, Math.min(p.jump.line, v.state.doc.lines)));
    v.dispatch({ selection: { anchor: line.from }, effects: EditorView.scrollIntoView(line.from, { y: "center" }) });
    v.focus();
  }, [p.jump]);

  return <div className="yaml-editor" ref={host} />;
}
