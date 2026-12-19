/* Synthetic component tests for the actual console script, without a browser or packages. */
"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

// Only the DOM operations used by these renderers. This does not emulate layout,
// browser events, polling, or focus behavior.
class Node {
  constructor(tag, text = "") {
    this.tag = tag;
    this.text = text;
    this.children = [];
    this.attributes = {};
    this.style = {};
  }
  append(child) { this.children.push(child); }
  setAttribute(name, value) { this.attributes[name] = value; }
  addEventListener() {}
  set textContent(value) {
    this.text = String(value);
    this.children = [];
  }
  get textContent() {
    return this.text + this.children.map((child) => child.textContent).join("");
  }
}

function components() {
  const file = path.resolve(__dirname, "../../skills/ajx/assets/console.js");
  const source = fs.readFileSync(file, "utf8");
  const boot = source.indexOf("  // ------------------------------------------------------------------ boot");
  assert.ok(boot > 0, "console boot boundary must remain explicit");
  let script = source.slice(0, boot);
  // Expose private renderers only in this test copy. Production keeps its IIFE
  // boundary and boot behavior; no test exports are shipped to the browser.
  const moduleReturn = "return { supported, render };";
  assert.equal(script.split(moduleReturn).length, 3, "expected Live and Results modules");
  script = script.replace(moduleReturn,
    "return { supported, render, verify(s, r) { L.s = s; return verifySection(s, r); } };");
  script = script.replace(moduleReturn, "return { supported, render, outcome };");
  // The Plan tab's pure helpers: what the short list and the Start card say.
  const shared = "shared: { envName,";
  assert.equal(script.split(shared).length, 2, "expected the Plan module's shared helpers");
  script = script.replace(shared, "plan: { warnLines, gloss, totalText, budgetHint, simulated }, " + shared);
  script += "\nglobalThis.components = { runStage, stageStatus, verificationBadge, verificationWarning, verifyText, modelHint, Live, Results, Coach };\n})();";
  const context = {
    Node, URLSearchParams, location: { hash: "" },
    sessionStorage: { getItem: () => null },
    document: { createElement: (tag) => new Node(tag), createTextNode: (text) => new Node("#text", text) },
  };
  vm.runInNewContext(script, context, { filename: file, timeout: 1000 });
  return context.components;
}

const ui = components();
const verify = (outcome = "succeeded") => ({
  outcome, passed: 1, total: 2, auth_errors: [],
  checks: [{ name: "synthetic check", passed: true, location: "environment", detail: "" }],
});
const snapshot = () => ({ process: { state: "idle" }, plan_model: { checks: [] } });
const run = (verification) => ({
  verify: verification, stages: [], execute: { status: "done" }, result: {}, current: null,
});
function descendants(node) {
  return [node, ...node.children.flatMap(descendants)];
}

test("shared stage lookup preserves absent and first matching stage behavior", () => {
  assert.equal(ui.stageStatus({}, "verify"), null);
  const first = { name: "verify", status: "error", at: "synthetic time" };
  const r = { stages: [first, { name: "verify", status: "done" }] };
  assert.equal(ui.runStage(r, "verify"), first);
  assert.equal(ui.stageStatus(r, "verify"), "error");
  assert.equal(ui.stageStatus(r, "narrate"), null);
});

test("shared verification badges retain every label, tone, and count", () => {
  for (const [outcome, label, tone] of [
    ["succeeded", "Verified", "good"], ["partial", "Some checks failed", "warn"],
    ["failed", "Checks failed", "bad"], ["not_run", "No checks", ""],
    ["unrecognized", "unrecognized", ""],
  ]) {
    const badge = ui.verificationBadge(verify(outcome));
    assert.equal(badge.className, "badge " + tone);
    assert.equal(badge.textContent, `${label} (1/2)`);
  }
});

test("classic and live views render the same badge and credential warning", () => {
  const v = verify("partial");
  v.auth_errors = ["synthetic check"];
  const classic = ui.verifyText(v);
  const live = descendants(ui.Live.verify(snapshot(), run(v)));
  assert.equal(live.find((node) => node.className === "badge warn").textContent, classic[0].textContent);
  assert.equal(live.find((node) => node.className === "errbox").textContent, classic[1].textContent);
  assert.match(classic[1].textContent, /measured AJX's access, not the worker's result/);
  assert.match(classic[2].textContent, /synthetic check/);
  assert.match(live[0].textContent, /ran inside its environment/);
  assert.equal(ui.verificationWarning(verify()), null);
});

test("verification remains pending when no result exists", () => {
  assert.match(ui.verifyText(null)[0].textContent, /Runs after the worker stops/);
  const r = run(null);
  r.execute.status = null;
  assert.match(ui.Live.verify(snapshot(), r).textContent, /Runs after the worker stops/);
});

test("Results keeps stricter failed-start and credential-error outcomes", () => {
  const s = snapshot(), v = verify(), r = run(v);
  r.result.could_not_start = true;
  assert.equal(ui.Results.outcome(s, r)[0], "warn");
  assert.match(ui.Results.outcome(s, r)[2], /worker could not start/);
  r.result = {};
  v.auth_errors = ["synthetic check"];
  assert.equal(ui.Results.outcome(s, r)[0], "warn");
  assert.match(ui.Results.outcome(s, r)[2], /credential errors/);
  v.auth_errors = [];
  assert.equal(ui.Results.outcome(s, r)[0], "good");
  r.verify = null;
  r.stages = [{ name: "verify", status: "error" }];
  assert.match(ui.Results.outcome(s, r)[2], /checks failed to run/);
});

test("the plan box rules do not reserve tag space or allow a break anywhere", () => {
  // This holds only the rules that caused "Advance/d". Whether a title breaks inside a word is layout,
  // which needs a browser: check it there when changing these rules.
  const css = fs.readFileSync(path.resolve(__dirname, "../../skills/ajx/assets/console.css"), "utf8");
  const box = css.match(/\.cp-node\s*\{[^}]*\}/g) || [];
  assert.ok(box.some((rule) => /display:\s*flex/.test(rule) && /flex-wrap:\s*wrap/.test(rule)), "the box is a wrapping row");
  const titles = css.match(/\.cp-node\s*(?:>\s*)?b\s*\{[^}]*\}/g) || [];
  assert.ok(titles.length > 0, "the plan box title rule must exist");
  for (const rule of titles) {
    assert.doesNotMatch(rule, /overflow-wrap:\s*anywhere/);
    assert.doesNotMatch(rule, /word-break:\s*break-all/);
    assert.doesNotMatch(rule, /padding-right/);
  }
});

// ---------------------------------------------------------------- the Plan tab's short list and Start card
const planModel = (workers, reporter = "console-demo", run = {}) => ({
  workers: workers.map((cli, i) => ({ id: `w${i}`, cli, model: "", models: [], env: "@local" })),
  envs: [{ id: "@local", kind: "folder" }], reporter: { cli: reporter, model: "", auth: "" },
  run: { minutes: 5, attempts: 1, budget: "", parallel: 1, ...run },
});

test("a readiness warning is shown as short lines, with plain words for the common one", () => {
  const { warnLines, gloss } = ui.Coach.plan;
  const doctor = "an aws command or SDK call in the agent's tool shell that omits the task's --profile acts as 123456789012 (the model's account), "
    + "not as the task identity; teardown does not look there. Effective AWS environment settings AWS_REGION come from harness settings ~/.claude/settings.json; "
    + "skipping shell startup does not disable these harness settings";
  const lines = warnLines(doctor);
  assert.equal(lines.length, 4);
  assert.equal(lines[1], "Teardown does not look there.");
  assert.match(lines[2], /settings\.json\.$/, "a path with dots stays in one line");
  assert.equal(lines.join(" ").replace(/\W/g, "").toLowerCase(), doctor.replace(/\W/g, "").toLowerCase(), "no word of the warning is dropped");
  assert.match(gloss(doctor), /^In short: /);
  assert.equal(gloss("shell startup files are inherited"), null, "an unknown warning gets no invented summary");
});

test("the limit row says how much work Start asks for", () => {
  const { totalText, budgetHint } = ui.Coach.plan;
  assert.match(totalText(planModel(["console-demo"])), /^In all: 1 run, at most 5 min of worker time/);
  assert.match(totalText(planModel(["claude-code", "kiro-cli"], "claude-code", { attempts: 3 })), /^In all: 6 runs, at most 30 min/);
  const two = planModel(["claude-code"]);
  two.workers[0].models = ["sonnet", "opus"];
  assert.match(totalText(two), /^In all: 2 runs, at most 10 min/, "one run per compared model");
  assert.match(budgetHint(planModel(["claude-code"])), /Claude Code stops at this amount\.$/);
  assert.match(budgetHint(planModel(["claude-code", "kiro-cli"])), /other agents ignore it/);
  assert.match(budgetHint(planModel(["kiro-cli"])), /do not enforce a budget/);
});

test("only the all-simulated demo is called free", () => {
  const { simulated } = ui.Coach.plan;
  assert.equal(simulated(planModel(["console-demo"])), true);
  assert.equal(simulated(planModel(["console-demo", "claude-code"])), false, "one real worker can cost money");
  assert.equal(simulated(planModel(["console-demo"], "claude-code")), false, "a real reporter can cost money");
  assert.equal(simulated(planModel([])), false);
});

test("the model hint says the empty default once", () => {
  const own = ui.modelHint("claude-code", ["sonnet"], "Claude aliases follow your provider's defaults.");
  assert.equal(own.match(/leave it empty/gi).length, 1);
  const theirs = ui.modelHint("console-demo", [], "Use a model ID accepted by this agent, or leave it empty for the agent's default.");
  assert.equal(theirs.match(/leave it empty/gi).length, 1);
  assert.doesNotMatch(theirs, /suggestion does not confirm/, "nothing about suggestions when there are none");
});

test("every plan setting still has its control on the page", () => {
  // The nothing-lost list of the Plan editor: the model path each control edits. A redesign may move
  // a control or fold it away; it may not drop one.
  const source = fs.readFileSync(path.resolve(__dirname, "../../skills/ajx/assets/console.js"), "utf8");
  const plain = ["task.prompt", "task.materials", "task.fixture", "task.human", "task.setup", "run.minutes", "run.attempts", "run.budget",
    "run.parallel", "run.report_minutes", "run.workspace", "run.shell", "run.output_dir", "reporter.cli", "reporter.model", "reporter.auth",
    "account.on", "account.identity", "account.preflight", "account.teardown"];
  for (const key of plain) assert.ok(source.includes(`"${key}"`), `a control for ${key}`);
  const perItem = ["name", "type", "path", "contains", "run", "expect_exit", "expect_stdout", "where", "url", "expect_status", "expect_body",  // a check
    "id", "kind", "image", "network", "required", "limits", "docker_host", "tools",                                                         // an environment
    "cli", "model", "models", "effort", "config", "skills", "skillPaths", "auth", "env", "remove"];                                          // a worker
  for (const field of perItem) assert.ok(source.includes(`p("${field}")`), `a control for the ${field} of a check, environment or worker`);
  for (const box of ["task", "checks", "run", "reporter", "account", "advanced", "x-in", "x-out"]) {
    assert.ok(source.includes(`row("${box}",`), `the ${box} box is a row a person can open`);
  }
  for (const text of ["+ Add check", "+ Add worker to compare", "+ Add worker here", "+ Fresh folder on my machine", "+ Fresh profile on my machine",
    "+ Container", "Remove environment", "Remove worker", "Check now", "I accept these warnings for this run", "Run again here",
    "Run again in a fresh folder", "What this writes", "View trial.toml", "Advanced: details and trial.toml", "Apply recipe", "Show me", "Reload"]) {
    assert.ok(source.includes(text), `the “${text}” control`);
  }
});
