import { describe, expect, it } from "vitest";
import { addJob, addNeed, changedLines, readModel, removeJob, removeNeed, renameJob, setApproval, setRunsOn, setSecrets, updateStep, addStep, wouldCycle } from "./model";

const src = `version: 1
# Build on push
on:
  push: {}

jobs:
  # fast checks first
  lint:
    steps:
      - make lint   # inline note
  test:
    runs-on: linux
    steps:
      - name: Unit
        run: go test ./...
  build:
    needs: [lint, test]
    steps: [make build]
`;

function ok(r: { text: string } | { error: string }): string {
  if ("error" in r) throw new Error(r.error);
  return r.text;
}

describe("readModel", () => {
  it("reads jobs in order with ranges", () => {
    const m = readModel(src);
    expect(m.ok).toBe(true);
    expect(m.jobs.map((j) => j.key)).toEqual(["lint", "test", "build"]);
    expect(m.jobs[2].needs).toEqual(["lint", "test"]);
    expect(m.jobs[1].runsOn).toEqual(["linux"]);
    expect(m.jobs[1].steps[0]).toEqual({ name: "Unit", run: "go test ./..." });
    const lint = m.jobs[0];
    expect(src.slice(lint.from, lint.from + 4)).toBe("lint");
    expect(src.slice(lint.from, lint.to)).toContain("make lint");
  });

  it("reports syntax errors with a line", () => {
    const m = readModel("version: 1\njobs:\n  a: [\n");
    expect(m.ok).toBe(false);
    expect(m.syntaxError?.line).toBeGreaterThan(0);
  });
});

describe("edits keep comments and formatting", () => {
  it("addNeed", () => {
    const out = ok(addNeed(src, "test", "lint"));
    expect(out).toContain("# Build on push");
    expect(out).toContain("# fast checks first");
    expect(out).toContain("# inline note");
    expect(readModel(out).jobs[1].needs).toEqual(["lint"]);
    // needs is inserted after runs-on, before steps
    expect(out).toMatch(/runs-on: linux\n\s+needs: \[ lint \]\n\s+steps:/);
  });

  it("addNeed appends to an existing list", () => {
    const withDeploy = ok(addJob(src, "deploy"));
    const out = ok(addNeed(withDeploy, "build", "deploy"));
    expect(readModel(out).jobs.find((j) => j.key === "build")!.needs).toEqual(["lint", "test", "deploy"]);
  });

  it("refuses cycles", () => {
    const r = addNeed(src, "lint", "build");
    expect("error" in r && r.error).toMatch(/cycle/);
    expect(wouldCycle(readModel(src), "lint", "build")).toBe(true);
  });

  it("removeNeed drops the field when empty", () => {
    let out = ok(removeNeed(src, "build", "lint"));
    expect(readModel(out).jobs[2].needs).toEqual(["test"]);
    out = ok(removeNeed(out, "build", "test"));
    expect(out).not.toMatch(/needs/);
  });

  it("removeJob also removes references", () => {
    const out = ok(removeJob(src, "lint"));
    const m = readModel(out);
    expect(m.jobs.map((j) => j.key)).toEqual(["test", "build"]);
    expect(m.jobs[1].needs).toEqual(["test"]);
    expect(out).toContain("# Build on push");
  });

  it("renameJob updates needs", () => {
    const out = ok(renameJob(src, "test", "unit"));
    const m = readModel(out);
    expect(m.jobs.map((j) => j.key)).toEqual(["lint", "unit", "build"]);
    expect(m.jobs[2].needs).toEqual(["lint", "unit"]);
    expect("error" in renameJob(src, "test", "Bad Name")).toBe(true);
    expect("error" in renameJob(src, "test", "lint")).toBe(true);
  });

  it("setRunsOn uses a scalar for one label and a list for more", () => {
    let out = ok(setRunsOn(src, "lint", ["linux"]));
    expect(out).toMatch(/lint:\n\s+steps:[\s\S]*|runs-on: linux/);
    out = ok(setRunsOn(out, "lint", ["linux", "docker"]));
    expect(readModel(out).jobs[0].runsOn).toEqual(["linux", "docker"]);
    out = ok(setRunsOn(out, "lint", []));
    expect(readModel(out).jobs[0].runsOn).toEqual([]);
  });

  it("approval toggles", () => {
    const out = ok(setApproval(src, "build", true));
    expect(readModel(out).jobs[2].approval).toBe(true);
    expect(readModel(ok(setApproval(out, "build", false))).jobs[2].approval).toBe(false);
  });

  it("updateStep keeps shorthand and writes block scalars for multi-line", () => {
    let out = ok(updateStep(src, "lint", 0, { run: "make lint-all" }));
    expect(out).toContain("- make lint-all");
    out = ok(updateStep(out, "test", 0, { name: "Unit", run: "go vet ./...\ngo test ./..." }));
    expect(out).toMatch(/run: \|-?\n/);
    expect(readModel(out).jobs[1].steps[0].run).toBe("go vet ./...\ngo test ./..."); // exact round-trip
    out = ok(addStep(out, "build"));
    expect(readModel(out).jobs[2].steps).toHaveLength(2);
  });

  it("addJob picks up a fresh key", () => {
    const out = ok(addJob(src, "deploy", ["build"]));
    const d = readModel(out).jobs.find((j) => j.key === "deploy")!;
    expect(d.needs).toEqual(["build"]);
    expect(d.steps).toHaveLength(1);
    expect("error" in addJob(src, "lint")).toBe(true);
  });
});

describe("changedLines", () => {
  it("finds the changed block", () => {
    expect(changedLines("a\nb\nc", "a\nB\nc")).toEqual({ from: 2, to: 2 });
    expect(changedLines("a\nc", "a\nb\nc")).toEqual({ from: 2, to: 2 });
    expect(changedLines("a\nb", "a\nb")).toBeNull();
  });
});

describe("setSecrets", () => {
  it("writes a flow list, reads it back, and removes the key when empty", () => {
    const withS = ok(setSecrets(src, "build", ["NPM_TOKEN", "AWS_KEY"]));
    expect(withS).toContain("secrets: [ NPM_TOKEN, AWS_KEY ]");
    expect(readModel(withS).jobs.find((j) => j.key === "build")!.secrets).toEqual(["NPM_TOKEN", "AWS_KEY"]);
    const without = ok(setSecrets(withS, "build", []));
    expect(without).not.toContain("secrets");
  });
});
