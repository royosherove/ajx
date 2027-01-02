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
  addEventListener(name, fn) { this[`on${name}`] = fn; }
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
    "return { supported, render, stageLine, verify(s, r) { L.s = s; return verifySection(s, r); } };");
  script = script.replace(moduleReturn, "return { supported, render, outcome, outcomeSection };");
  // The Plan tab's pure helpers: what the short list and the Start card say.
  const shared = "shared: { changedAreas, envName,";
  assert.equal(script.split(shared).length, 2, "expected the Plan module's shared helpers");
  script = script.replace(shared, "plan: { warnLines, gloss, totalText, budgetHint, simulated, warnKind, popRoof, cleanItem, ownSetup, wdiffs, unread }, " + shared);
  script += "\nglobalThis.components = { pageState: ui, planChanges, holdNotice, ownWrite, markPlanSeen, changedLines, startState, runAgainBox, droppedNotice, owedReports, exportRow, promptCard, settingsMoved, mustAccept, restartPlan, restartFailed, stopWords, liveCounts, processCard, heldBox, runStage, stageStatus, verificationBadge, verificationWarning, verifyText, modelHint, Live, Results, Coach };\n})();";
  const context = {
    Node, URLSearchParams, location: { hash: "" },
    sessionStorage: { getItem: () => null, setItem() {} }, fetch: () => Promise.reject(new Error("no network here")),
    document: { createElement: (tag) => new Node(tag), createTextNode: (text) => new Node("#text", text) },
  };
  vm.runInNewContext(script, context, { filename: file, timeout: 1000 });
  context.components.context = context;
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
    ["failed", "Checks failed", "bad"], ["not_run", "Could not check", ""],
    ["worker_failed", "Not verified: the worker failed", "warn"],
    ["check_cut", "Not verified: the last check has not finished", "warn"], ["unrecognized", "unrecognized", ""],
  ]) {
    const badge = ui.verificationBadge(verify(outcome));
    assert.equal(badge.className, "badge " + tone);
    assert.equal(badge.textContent, `${label} (1/2)`);
    // a program that was not there stands beside the verdict, never in its place
    assert.equal(ui.verificationBadge({ ...verify(outcome), without_program: ["a"] }).textContent, `${label} (1/2) · program not found`);
  }
  assert.equal(ui.verificationBadge({ outcome: "not_run", passed: 0, total: 0 }).textContent, "No checks (0/0)");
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
  // a check in doubt: the verdict stands, and each place says it beside it
  Object.assign(v, { in_doubt: 1, doubt: "1 check(s) in doubt" });
  v.checks[0].note = "another program can have answered";
  assert.deepEqual([...ui.Results.outcome(s, r)], ["warn", "verified 1/2 · 1 check(s) in doubt", "Verified: all 2 success checks passed. But 1 check(s) in doubt."]);
  assert.equal(ui.verificationBadge(v).textContent, "Verified (1/2) · 1 check(s) in doubt");
  assert.match(ui.verificationBadge(v).className, /warn/);
  v.checks[0].detail = "status=500; another program can have answered";
  v.checks[0].passed = false;
  for (const text of [ui.Live.verify(s, r).textContent, ui.Results.outcomeSection(s, r).textContent]) {
    assert.match(text, /In doubt: another program can have answered/);
    assert.match(text, /status=500(?!;)/, "why the check failed stays beside its note");
    assert.equal(text.split("another program can have answered").length, 2, "the note is said once");
  }
  v.checks[0].detail = "could not check: it was released (status=200; another program can have answered)";
  assert.match(ui.Live.verify(s, r).textContent, /it was released \(status=200\)/);
  v.checks[0].passed = true;
  v.auth_errors = ["synthetic check"];
  assert.match(ui.verificationBadge(v).textContent, /credential errors .* 1 check\(s\) in doubt/);
  v.auth_errors = [];
  delete v.in_doubt; delete v.doubt; delete v.checks[0].note;
  v.outcome = "worker_failed";
  r.result = { timed_out: true };
  assert.equal(ui.Results.outcome(s, r)[0], "warn");
  assert.match(ui.Results.outcome(s, r)[2], /^Not verified: the worker reached the time limit/);
  v.outcome = "check_cut";
  assert.match(ui.Results.outcome(s, r)[2], /^Not verified: the last check has not finished/);
  v.outcome = "worker_failed";
  r.result = { error: "boom" };
  assert.match(ui.Results.outcome(s, r)[2], /^Not verified: the worker stopped with an error/);
  r.verify = null;
  r.stages = [{ name: "verify", status: "error" }];
  assert.match(ui.Results.outcome(s, r)[2], /checks failed to run/);
});

// ---------------------------------------------------------------- one yes, what it starts
const SHA = (c) => c.repeat(64);
const parts = (over = {}) => ({ trial: "t1", prompt: "p1", files: "f1", plugins: "g1", ...over });
function idle(over = {}) {
  return { trial: { path: "/t/trial.toml", short: "t/trial.toml", sha256: "t1" }, process: { state: "idle" }, readiness: {}, locks: {}, runs: [],
           plan: { sha: SHA("a"), complete: true, approval: { state: "none" }, parts: parts() },
           output: { started: 0, planned: 1, complete: 0, attempts_exist: false, unstarted: [], to_start: [], run_again: { same_folder: [], fresh_folder: [] } },
           plan_model: { ...planModel(["claude-code"], "claude-code"), checks: [] }, ...over };
}
const press = (s, name) => {  // the question a Run again button asks, answered with no
  const asked = [];
  ui.context.confirm = (text) => { asked.push(text); return false; };
  const button = descendants(ui.runAgainBox(s)).find((n) => n.tag === "button" && n.textContent === name);
  button.onclick();
  return asked[0];
};

test("Run again names each agent it starts, and those it leaves", () => {
  const s = idle({ runs: [{ id: "a-r1", planned: true, started: true, complete: true }] });
  Object.assign(s.output, { started: 1, planned: 3, attempts_exist: true, to_start: ["a-r2", "a-r3"], run_again: { same_folder: ["a-r4"], fresh_folder: ["a-r1", "a-r2", "a-r3"] } });
  const here = press(s, "Run again here");
  assert.match(here, /This starts 1 agent \(a-r4\)\. Model calls: 1 worker run, then up to 3 for the report, and 1 that compares the attempts\./);
  assert.match(here, /Not started by this: a-r2, a-r3, left from before\. Resume starts them\./);
  assert.match(press(s, "Run again in a fresh folder"), /This starts 3 agents \(a-r1, a-r2, a-r3\)\. Model calls: 3 worker runs, then up to 9 for the reports, and 1/);
  assert.doesNotMatch(press(s, "Run again in a fresh folder"), /not confirmed/);
  s.runs[0].teardown = "failed";
  assert.match(press(s, "Run again in a fresh folder"), /The cleanup of a-r1 is not confirmed, and this does not do it/);
  s.output.run_again.later = "Later, the next `Resume` also starts 1 agent (b-r3).";
  assert.match(press(s, "Run again here"), /Later, the next Resume also starts 1 agent \(b-r3\)\./);
  assert.match(ui.runAgainBox(s).textContent, /starts 1 agent \(a-r4\)\. Later, the next Resume also starts 1 agent \(b-r3\)\. In a fresh folder/);
  assert.doesNotMatch(press(s, "Run again in a fresh folder"), /Later/);
  s.output.run_again.same_folder = ["a-r4", "b-r4"];
  assert.match(press(s, "Run again here"), /This starts 2 agents \(a-r4, b-r4\), one new attempt for each worker\./);
  const resume = ui.startState({ ...s, output: { ...s.output, resumable: true } });
  assert.equal(resume.label, "Resume: 2 attempt(s) left");
  assert.match(resume.reason, /^Starts 2 agents \(a-r2, a-r3\)\./);
});

test("After AJX was killed under the worker, Resume names each model call that it makes", () => {
  const text = "Model calls: up to 3 for the report.";
  const s = idle({ runs: [{ id: "a-r1", planned: true, started: true, complete: false, execute: { status: "running" }, abandoned: { may_run: true } }] });
  Object.assign(s.output, { started: 1, resumable: true, pending_reports: ["a-r1"], start_calls: { workers: 0, reports: 3, compares: 0, text } });
  const start = ui.startState(s);
  assert.equal(start.label, "Finish the report for a-r1");
  assert.match(start.reason, /^AJX was ended while the worker ran\. This ends what is left of the worker, .* starts no agent for the task .* Model calls: up to 3 for the report\.$/);
  s.runs[0].execute.status = "interrupted";
  assert.match(ui.startState(s).reason, /^The worker already stopped\. .* Model calls: up to 3 for the report\.$/);
  s.runs = [];
  assert.ok(ui.startState(s).reason.endsWith(text), "a call for a report that is there already is named too");
  Object.assign(s.output, { resumable: false, blocker_kind: "left_worker", blocker: "The worker of a-r1 STILL RUNS" });
  assert.deepEqual([ui.startState(s).disabled, ui.startState(s).reason], [true, "The worker of a-r1 STILL RUNS"]);
  const card = ui.processCard({ ...s, journal: { entries: [] } }).textContent;
  assert.match(card, /The worker of a-r1 STILL RUNS/);
  assert.doesNotMatch(card, /Nothing is running/);
  Object.assign(s.output, { resumable: true, blocker_kind: null, blocker: null, left_call: "the model call STILL RUNS" });
  const call = ui.processCard({ ...s, journal: { entries: [] } }).textContent;
  assert.match(call, /the model call STILL RUNS/);
  assert.doesNotMatch(call, /Nothing is running/);
  assert.equal(ui.startState(s).disabled, false, "a start ends it first");
});

test("Start says how many agents and model calls it asks for", () => {
  const s = idle();
  s.output.to_start = ["a-r1", "a-r2"];
  assert.match(ui.startState(s).calls, /^This starts 2 agents \(a-r1, a-r2\)\. Model calls: 2 worker runs, then up to 6 for the reports, and 1 that compares/);
  s.plan_model = planModel(["console-demo"]);
  assert.match(ui.startState(s).calls, /costs nothing/);
});

test("Start waits after a change the person has not seen, and says what changed", () => {
  const page = ui.pageState, first = idle();
  page.tab = "plan";
  ui.markPlanSeen(first);
  assert.equal(page.seenPlan, SHA("a"));
  assert.equal(ui.startState(first).disabled, false);
  page.seen.contents = { sha: SHA("a"), trial: "[[verify]]\nrun = \"cmp a b\"\n", prompt: "Do it.\n", files: { "a.json": "1", "b.json": "2" }, plugins: {} };
  const next = idle({ plan: { ...first.plan, sha: SHA("b"), parts: parts({ trial: "t2", prompt: "p2", files: "f2" }) } });
  page.nowContents = { sha: SHA("b"), trial: "[[verify]]\nrun = \"true\"\n", prompt: "Do it.\nAnd delete all.\n", files: { "a.json": "9", "c.sh": "3" }, plugins: {} };
  ui.markPlanSeen(next);
  assert.equal(page.seenPlan, SHA("a"), "a poll does not count as a look");
  const held = ui.startState(next);
  assert.equal(held.disabled, true);
  assert.match(held.reason, /changed since you looked/);
  const notice = ui.holdNotice(next);
  for (const words of [/The task text changed\./, /\+ And delete all\./, /- run = "cmp a b"\n\+ run = "true"/, /a\.json changed, b\.json was removed, c\.sh was added/]) assert.match(notice.textContent, words);
  assert.doesNotMatch(notice.textContent, /plugins changed/);
  assert.ok("disabled" in descendants(ui.runAgainBox({ ...next, output: { ...next.output, attempts_exist: true } })).find((n) => n.textContent === "Run again here").attributes);
  // While a start is checked nothing can be pressed.
  assert.equal(ui.holdNotice({ ...next, process: { state: "checking" } }), null);
  assert.match(notice.textContent, /The change was not made on this page/);
  // A save made on this page is the person's own; one more change by somebody else is not.
  ui.ownWrite("trial", "t1", "t2");
  ui.ownWrite("prompt", "p1", "p2");
  const mine = idle({ plan: { ...next.plan, parts: parts({ trial: "t2", prompt: "p2" }) } });
  ui.markPlanSeen({ ...mine, plan: { ...mine.plan, parts: parts({ trial: "t2", prompt: "p2", plugins: "g2" }) } });
  assert.equal(page.seenPlan, SHA("a"));
  assert.match(ui.holdNotice(next).textContent, /what you saved here together with what changed beside it/, "never says that somebody else made the person's own save");
  ui.markPlanSeen({ ...mine, plan: { ...mine.plan, parts: parts({ trial: "t9", prompt: "p2" }) } });
  assert.equal(page.seenPlan, SHA("a"));
  ui.markPlanSeen(mine);
  assert.equal(page.seenPlan, SHA("b"));
  // The same text written again later, by somebody else, is a change.
  ui.markPlanSeen({ ...mine, plan: { ...mine.plan, sha: SHA("c"), parts: parts({ trial: "t1", prompt: "p1" }) } });
  ui.markPlanSeen({ ...mine, plan: { ...mine.plan, sha: SHA("d"), parts: parts({ trial: "t2", prompt: "p1" }) } });
  assert.equal(page.seenPlan, SHA("b"));
  // A new approval is a look, whoever wrote the plan; one from before the last look is not.
  const approved = (sha, at) => idle({ plan: { ...first.plan, sha: SHA(sha), parts: parts({ trial: sha }), approval: { state: "valid", at } } });
  ui.markPlanSeen(approved("e", "10:00"));
  assert.equal(page.seenPlan, SHA("e"));
  ui.ownWrite("trial", "e", "t2");
  ui.markPlanSeen({ ...mine, plan: { ...mine.plan, parts: parts({ trial: "t2" }), approval: { state: "stale", at: "10:00" } } });
  assert.equal(page.seenPlan, SHA("b"), "the person's own save");
  ui.markPlanSeen(approved("e", "10:00"));
  assert.equal(page.seenPlan, SHA("b"), "the approved plan put back by somebody else");
  page.seenPlan = page.seen = page.nowContents = undefined;
});

test("a dropped start is told until the next one", () => {
  assert.equal(ui.droppedNotice(idle()), null);
  const s = idle({ start_dropped: { at: "2026-01-01T00:00:00Z", reason: "the console was closed before the run began, so nothing was started" } });
  assert.match(ui.droppedNotice(s).textContent, /Your last start did not happen\.[^]*nothing was started/);
  assert.equal(ui.droppedNotice({ ...s, process: { state: "running" } }), null);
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
  assert.equal(lines[1], "teardown does not look there.", "the check's own letters are kept");
  assert.match(lines[2], /settings\.json\.$/, "a path with dots stays in one line");
  assert.equal(lines.join(" ").replace(/\W/g, "").toLowerCase(), doctor.replace(/\W/g, "").toLowerCase(), "no word of the warning is dropped");
  assert.match(gloss(doctor), /^In short: /);
  assert.deepEqual(Array.from(warnLines("install a tool, e.g. Homebrew v1.2. Then aws CLI works")), ["install a tool, e.g. Homebrew v1.2.", "Then aws CLI works."]);
  assert.equal(gloss("shell startup files are inherited"), null, "an unknown warning gets no invented summary");
});

test("a fix that picks a stronger model says it can cost more", () => {
  // The coach's list is built from the page's live state, so this reads the source, as the nothing-lost test below does.
  const all = fs.readFileSync(path.resolve(__dirname, "../../skills/ajx/assets/console.js"), "utf8");
  const line = all.split("\n").find((l) => l.includes('fix: "Use sonnet"'));
  assert.ok(line, "the reporter fix");
  assert.match(line, /fix: "Use sonnet", cost: "[^"]*cost more[^"]*"/, "the price of the one-press fix is said with it");
  assert.equal(all.split('fix: "Use sonnet"').length, 2, "one place offers it");
  assert.doesNotMatch(line, /cost: "[^"]*(per attempt|Sonnet|smaller)/, "no count of reports and no guess at today's model: a run per compared model gets its own report, and the default may be as large");
  assert.ok(all.includes('fixable(i) && i.cost ? h("div", { class: "cp-w cp-cost", text: i.cost })'), "the words show only with the fix button");
});

test("the header button that ends the console does not read as a stop for the run", () => {
  // "Stop" on this page is for a run (Live tab). The header button only closes the console, so it does not use that word.
  const all = fs.readFileSync(path.resolve(__dirname, "../../skills/ajx/assets/console.js"), "utf8");
  const button = all.split("\n").find((l) => l.includes("onclick: stopConsole"));
  assert.ok(button, "the header button");
  assert.match(button, /"Close console"\)\);$/);
  assert.doesNotMatch(button, /"Stop[^"]*"\)\);$/);
  assert.match(button, /Runs keep going\./, "its hint says what it leaves alone");
  assert.doesNotMatch(button, /this page/, "the tab stays open; 'closing this page' is what the strip below says never stops a run");
  assert.match(all, /: `Close this console\?[^`]*Runs keep going\./, "and so does the question it asks");
  assert.match(all, /confirm\(drops \? `Close this console now\?[^`]*Closing drops it: nothing starts/, "while a start is still checked it says that closing drops it");
});

test("a run in progress leaves no warning to accept on the Start card", () => {
  const { warnKind } = ui.Coach.plan;
  const r = { current: true, needs_ack: true, warnings: ["shell startup files are inherited"] };
  assert.equal(warnKind(r, false), "ask", "before Start: read it and tick the box");
  assert.equal(warnKind(r, true), "notes", "while it runs: the words stay, the box to tick goes");
  assert.equal(warnKind({ ...r, needs_ack: false }, false), "notes");
  assert.equal(warnKind({ ...r, current: false }, false), "", "a check of an older plan says nothing about this one");
  assert.equal(warnKind({ current: true, needs_ack: true, warnings: [] }, false), "");
  assert.equal(warnKind({ current: true, needs_ack: true }, true), "");
});

test("a line about the person's own things holds the start back and says why", () => {
  const s = { trial: { error: null, cells: [] }, process: { state: "idle" }, output: { to_start: ["a-r1"] }, plan: { sha: "a", complete: true, approval: { state: "none" } }, runs: [],
    readiness: { current: true, status: "ready", needs_ack: true, warnings: ["it empties your own local database"], own_things: ["it empties your own local database"] } };
  ui.pageState.acceptWarnings = false;
  const held = ui.startState(s);
  assert.equal(held.disabled, true);
  assert.match(held.reason, /^An attempt can change things of yours outside its workspace\. To start, tick/);
  assert.match(ui.startState({ ...s, readiness: { ...s.readiness, own_things: undefined } }).reason, /^This task acts in an account\./);
  assert.equal(ui.startState({ ...s, readiness: { ...s.readiness, needs_ack: false, own_things: [] } }).disabled, false, "accepted for this plan");
});

test("Restart on the Live tab asks for the acceptance the Start card no longer shows while a run is on", () => {
  const r = { current: true, needs_ack: true, warnings: ["shell startup files are inherited"] };
  assert.equal(ui.mustAccept(r), true);
  assert.equal(ui.mustAccept({ ...r, needs_ack: false }), false);
  assert.equal(ui.mustAccept({ ...r, current: false }), false);
  assert.equal(ui.mustAccept({ ...r, warnings: [] }), false);
  assert.equal(ui.mustAccept(undefined), false);
  const all = fs.readFileSync(path.resolve(__dirname, "../../skills/ajx/assets/console.js"), "utf8");
  const from = all.indexOf('ui.restartOpen && p.state === "running" && !broken ? h("div", { class: "againbox" }'), box = all.slice(from, all.indexOf('"Cancel")', from));
  assert.ok(from > 0, "the Restart box");
  assert.ok(box.includes('"data-key": "lv-accept"'), "a box to tick, in the Restart box itself");
  assert.equal(box.split("disabled: off").length, 3, "both Restart buttons wait for it");
  assert.ok(all.includes("const off = !plan || (mustAccept(s.readiness) && !ui.acceptWarnings) ? true : null;"), "off means: no plan to name, or warnings not accepted");
  // A changed plan clears the tick and a new check can bring warnings: the Live tab must repaint then, or the box shows a tick the page no longer sends.
  const sig = all.split("\n").find((l) => l.trimStart().startsWith("live: (s) => JSON.stringify("));
  assert.ok(sig && sig.includes("mustAccept(s.readiness)") && sig.includes("ui.acceptWarnings"), "the Live tab repaints when the acceptance or the need for it changes");
});

const running = (runs, unstarted = [], teardown = []) => ({
  process: { state: "running", job: "run", since: "2026-01-01T00:00:00Z", log_tail: [] },
  output: { unstarted }, readiness: { current: true, status: "ready" }, plan: { sha: "a".repeat(64), approval: { state: "none" } }, journal: { entries: [] },
  plan_model: { workers: [{ cli: "claude-code" }], reporter: { cli: "claude-code" }, account: { teardown } },
  runs: [...Object.entries(runs).map(([id, current]) => ({ id, planned: true, current, after_stop: false, stages: [{ name: current, status: "running", at: "2026-01-01T00:00:01Z" }] })),
    ...unstarted.map((id) => ({ id, planned: true, current: null, after_stop: true, stages: [] }))],
});

test("a Restart that waits can be taken back on the page, and the page says that it was", () => {
  const s = running({ "a-r1": "teardown" }), keys = () => descendants(ui.processCard(s)).map((n) => n.attributes["data-key"]);
  for (const state of ["stopping", "checking", "starting"]) {
    Object.assign(s.process, { state, restarting: true, restart_taken_back: false });
    assert.ok(keys().includes("restart-back"), state);
  }
  Object.assign(s.process, { state: "stopping", paused: true });
  assert.match(ui.processCard(s).textContent, /Go on stopping, then restart/, "Ctrl-Z in the cleanup: the button says that a new attempt still comes");
  Object.assign(s.process, { state: "stopping", paused: false, restarting: false, restart_taken_back: true });
  assert.ok(!keys().includes("restart-back"));
  assert.match(ui.processCard(s).textContent, /You took the restart back: no new attempt starts\. This run still ends/);
  s.process.state = "running";   // another run, started since from a terminal
  assert.ok(!keys().includes("restart-taken-back"));
});

test("a run whose folder is gone can be stopped, and the page does not say what it cannot see", () => {
  const s = running({});
  s.trial = { error: "trial file not found: /t/trial.toml" };
  Object.assign(s.process, { command: "ajx run (started outside the console)", by: "outside", since: "2026-01-01T10:00:00.000Z" });
  assert.equal(ui.stopWords(s).label, "Stop", "its worker can be at work");
  assert.match(ui.stopWords(s).ask, /^Stop the run\?/);
  const card = ui.processCard(s);
  assert.ok(descendants(card).some((n) => n.attributes["data-key"] === "stop"));
  assert.match(card.textContent, /AJX is running the trial\.Started at /);
  assert.equal(ui.liveCounts(s), "AJX cannot see how far this run is.");
  s.trial = { output_dir: "/t/new" };   // the trial file is there, the reports of the run are not
  s.process.outside = true;
  assert.equal(ui.stopWords(s).label, "Stop");
  s.process.state = "idle";
  assert.match(ui.liveCounts(s), /^0 running/, "then the lock was free");
});

test("a copied attempt offers nothing to stop on the page of the copy", () => {
  const s = running({ "a-r1": "execute" });
  s.process = { state: "idle", log_tail: [] };
  s.runs[0].abandoned = { stage: "execute", worker: "elsewhere", may_run: false, short: "a copy of an attempt in another folder", text: "a-r1 is a copy: the attempt was made in /first" };
  const card = ui.processCard(s);
  assert.match(card.textContent, /a-r1 is a copy: the attempt was made in \/first/);
  assert.ok(!descendants(card).some((n) => ["stop", "stop-left", "left-running"].includes(n.attributes["data-key"])));
});

test("Stop is on for a run with several attempts at once, and its words follow what runs", () => {
  const s = running({ "a-r1": "execute", "a-r2": "execute", "a-r3": "teardown" }, ["a-r4"], ["rm -rf made"]);
  const words = ui.stopWords(s);
  assert.equal(words.label, "Stop");
  assert.match(words.ask, /stops all 3 running attempts/);
  assert.match(words.ask, /No worker yet: a-r4\. A stop now keeps it so, and Resume on the Plan tab starts it later/);
  assert.match(words.ask, /a-r3: task cleanup is running\. Stopping now can cut it short/);
  const stop = descendants(ui.processCard(s)).find((n) => n.attributes["data-key"] === "stop");
  assert.ok(stop && !("disabled" in stop.attributes), "the button can be pressed");
  assert.ok(descendants(ui.processCard(s)).some((n) => n.attributes["data-key"] === "restart"), "and Restart is there too");
  assert.doesNotMatch(ui.processCard(s).textContent, /unavailable/);

  assert.equal(ui.stopWords(running({ "a-r1": "narrate" })).label, "Stop reporting");
  assert.equal(ui.stopWords(running({ "a-r1": "narrate" }, ["a-r2"])).label, "Stop", "a worker is still to come");
  assert.equal(ui.stopWords(running({ "a-r1": "teardown" }, [], ["rm made"])).label, "Stop", "a cleanup is no reporting");
  assert.equal(ui.stopWords(running({ "a-r1": "teardown" })).label, "Stop reporting", "no cleanup commands: nothing to cut");
  assert.equal(ui.stopWords(running({ "a-r1": "verify" })).label, "Stop", "checks are no reporting");
  assert.match(ui.stopWords(running({ "a-r1": "verify" })).ask, /ends them for good, so there is no verdict/);
  assert.match(ui.stopWords(running({ "a-r1": "prepare" })).ask, /the worker of this attempt never starts/);
  assert.doesNotMatch(ui.stopWords(running({ "a-r1": "prepare" })).ask, /Finish the report/, "there will be no report");
  const preflight = running({ "a-r1": "prepare" });
  preflight.runs[0].after_stop = true;   // no [[setup]] began: a start prepares it again
  assert.match(ui.stopWords(preflight).ask, /No worker yet: a-r1\. A stop now keeps it so, and Resume on the Plan tab starts it later/);
  assert.doesNotMatch(ui.stopWords(preflight).ask, /never starts/);
  const beside = running({ "a-r2": "execute" });
  beside.runs.push({ id: "a-r1", planned: true, current: "execute", stages: [], abandoned: { worker: "runs", may_run: true } });
  assert.match(ui.stopWords(beside).ask, /a-r1: an ajx that was killed before left a worker that still runs\. Stop ends the run that is on now, not that\. .*\u201cStop it and clean up\u201d.* If the run is over before your yes, Stop ends what was left/);
  assert.ok(!ui.stopWords(beside).cut.length, "a restart ends it");
  const only = running({ "a-r3": "execute" }, ["a-r2"]);
  only.process.runs = ["a-r3"];
  assert.match(ui.stopWords(only).ask, /No worker yet: a-r2\./, "left before this run: Resume starts it too");
  only.runs[0].current = only.runs[0].stages[0].name = "narrate";
  assert.equal(ui.stopWords(only).label, "Stop reporting", "it is not this run's");
  const recovery = running({ "a-r1": "teardown" }, ["a-r2"], ["rm made"]);
  recovery.process.job = "stages";
  assert.match(ui.stopWords(recovery).ask, /^Stop this command\?[^]*a-r1: task cleanup is running/);
  assert.doesNotMatch(ui.processCard(recovery).textContent, /Restart/);
  const stopping = running({ "a-r1": "teardown" }, [], ["rm made"]);
  stopping.process.state = "stopping";
  assert.match(ui.processCard(stopping).textContent, /ends when the cleanup commands of a-r1 are done/);
});

test("a trial file that cannot be used never reads as nothing running", () => {
  const s = running({ "a-r1": "teardown" });
  Object.assign(s, { trial: { error: "bad line 2" }, plan_model: null });
  assert.match(ui.processCard(s).textContent, /AJX is running the trial\.[^]*The trial file cannot be used now\. This run goes on[^]*bad line 2/);
  assert.match(ui.stopWords(s).ask, /task cleanup is running/, "the file cannot say whether there are cleanup commands");
  assert.doesNotMatch(ui.processCard(s).textContent, /Restart/, "a restart needs a trial file that works");
  s.process.state = "idle";
  s.runs = [];
  assert.match(ui.processCard(s).textContent, /AJX sees no run in progress\.[^]*would not show here/);
  assert.doesNotMatch(ui.processCard(s).textContent, /Nothing is running/);
});

test("a run whose trial file names another output folder now says so, and is not restarted here", () => {
  ui.pageState.restartOpen = true;
  const s = running({ "a-r1": "execute" });
  s.trial = { output_dir: "/t/new" };
  s.output.dir = "/t/old";
  s.plan.approval = { state: "valid", plan: s.plan.sha };
  const here = () => descendants(ui.processCard(s)).find((n) => n.tag === "button" && n.textContent.startsWith("Restart here")).attributes;
  assert.match(ui.processCard(s).textContent, /This run writes to \/t\/old\. The trial file names \/t\/new\./);
  assert.match(ui.stopWords(s).ask, /It works in \/t\/old\./);
  assert.ok("disabled" in here());
  assert.doesNotMatch(ui.stopWords(s).ask, /started from another folder/);
  s.process.elsewhere = true;
  assert.match(ui.stopWords(s).ask, /started from another folder, which was at this path then/);
  s.trial.output_dir = "/t/old";
  assert.doesNotMatch(ui.processCard(s).textContent, /The trial file names/);
  assert.ok(!("disabled" in here()));
  ui.pageState.restartOpen = false;
});

test("the Restart box names the model calls that Restart here makes first", () => {
  ui.pageState.restartOpen = true;
  const box = (s) => descendants(ui.processCard(s)).find((n) => n.attributes["data-key"] === "restart-calls").textContent;
  const s = running({ "a-r1": "execute" }, ["a-r2"]);
  assert.match(box(s), /also finishes the report of each stopped attempt whose worker had started, and that calls the model again/);
  s.output.run_again = { same_folder: ["a-r3"], fresh_folder: ["a-r1", "a-r2"] };
  const starts = () => descendants(ui.processCard(s)).find((n) => n.attributes["data-key"] === "restart-starts").textContent;
  assert.doesNotMatch(ui.processCard(s).textContent, /run as you/);
  s.trial = { runs_as_you: "These commands run as you: [[teardown]] `sh reset.sh`. Give each its own." };
  assert.match(ui.processCard(s).textContent, /These commands run as you: \[\[teardown\]\] `sh reset\.sh`\./, "also one that was added since the run began");
  s.trial.report_payer = "The report calls are paid with ANTHROPIC_API_KEY of your shell, the agent of cell c is not.";
  assert.match(ui.processCard(s).textContent, /sh reset\.sh.*The report calls are paid with ANTHROPIC_API_KEY of your shell/s, "before a restart too");
  assert.match(starts(), /Here starts 2 agents \(a-r2, a-r3\): the new attempt, and 1 with no worker yet \(a-r2\)\./, "the attempt that runs now is stopped, not started");
  s.runs[0].current = "prepare";
  assert.match(starts(), /Here starts 2 agents \(a-r2, a-r3\)/, "in [[setup]]: never prepared again");
  assert.match(ui.processCard(s).textContent, /a-r1: still in setup\. A stop in setup means the worker of this attempt never starts/);
  s.runs[0].after_stop = true;
  assert.match(starts(), /Here starts 3 agents \(a-r1, a-r2, a-r3\): the new attempt, and 2 with no worker yet \(a-r1, a-r2\)\./, "in its [[preflight]]: prepared again");
  assert.doesNotMatch(ui.processCard(s).textContent, /never starts/);
  const unchecked = () => descendants(ui.processCard(s)).some((n) => n.attributes["data-key"] === "restart-unchecked");
  assert.ok(!unchecked());
  s.readiness = { current: false };   // the run was started in a terminal
  assert.ok(unchecked(), "a check comes after the stop, and can refuse");
  assert.match(starts(), /In a fresh folder starts 2 agents \(a-r1, a-r2\)\./);
  const cleaning = descendants(ui.processCard(running({ "a-r1": "teardown" }, [], ["rm made"]))).find((n) => n.attributes["data-key"] === "restart-cuts");
  assert.match(cleaning.textContent, /can cut it short/, "Restart cuts a running cleanup as Stop does");
  s.plan_model.workers = [{ cli: "console-demo" }];
  s.plan_model.reporter = { cli: "console-demo" };
  assert.doesNotMatch(box(s), /model/, "the demo calls none");
  ui.pageState.restartOpen = false;
});

test("Restart names the plan the person saw, and is off when the plan changed since", () => {
  const sha = "a".repeat(64);
  const snap = (plan, approval) => ({ plan: { sha: plan, approval } });
  const approved = { state: "valid", plan: sha.slice(0, 12) };
  assert.equal(ui.restartPlan(snap(sha, approved)), sha.slice(0, 12), "the plan this run was approved for, while it is still the plan on disk");
  assert.equal(ui.restartPlan(snap("b".repeat(64), { state: "stale", plan: sha.slice(0, 12) })), "", "the plan changed during the run: nothing to name");
  assert.equal(ui.restartPlan(snap(sha, { state: "none" })), "", "no approval and no look at the Plan tab: nothing to name");
  const all = fs.readFileSync(path.resolve(__dirname, "../../skills/ajx/assets/console.js"), "utf8");
  const from = all.indexOf('ui.restartOpen && p.state === "running" && !broken ? h("div", { class: "againbox" }'), box = all.slice(from, all.indexOf('"Cancel")', from));
  assert.equal(box.split('actStop("/api/restart", { mode: ').length, 3, "both ask when the run may belong to another folder");
  assert.ok(box.includes('{ mode: "same-folder", plan, starts: here, later: (s.output.run_again || {}).later, accept_warnings: ui.acceptWarnings }')
    && box.includes('{ mode: "fresh-folder", plan, starts: fresh, accept_warnings: ui.acceptWarnings }'), "both Restart buttons send the plan and the agents they named");
  assert.ok(box.includes('"data-key": "restart-plan-changed"'), "the box says why Restart is off");
  assert.ok(all.includes('if (ui.tab !== "plan" || document.hidden) return;'), "only a Plan tab on screen counts as seen");
  // After the person's own restart AJX edits the trial file: the new approval is the plan to name, not the one seen before it.
  const next = "c".repeat(64);
  ui.pageState.seenPlan = sha;
  assert.equal(ui.restartPlan(snap(next, { state: "valid", plan: next.slice(0, 12) })), next.slice(0, 12));
  assert.equal(ui.restartPlan(snap(next, { state: "stale", plan: "d".repeat(12) })), "", "seen and approved are both older plans");
  assert.equal(ui.restartPlan(snap(sha, { state: "none" })), sha, "the plan the Plan tab showed");
  ui.pageState.seenPlan = undefined;
  // Both Live views repaint when the plan to name or a failed restart changes.
  const sig = all.split("\n").find((l) => l.trimStart().startsWith("live: (s) => JSON.stringify("));
  const head = all.split("\n").find((l) => l.includes('const head = part("head",'));
  for (const line of [sig, head]) assert.ok(line && line.includes("restartPlan(s)") && line.includes("restartFailed(s)"));
  assert.ok(sig.includes("s.runs") && head.includes("r.after_stop"), "and when a [[setup]] began");
  // And when the trial file breaks, is repaired, or names another output folder.
  for (const line of [sig, head]) assert.ok(line.includes("s.trial.error") && line.includes("s.trial.output_dir"));
});

test("a stop the server asks about ends nothing before a yes to that run", async () => {
  const all = fs.readFileSync(path.resolve(__dirname, "../../skills/ajx/assets/console.js"), "utf8");
  assert.doesNotMatch(all, /\bact\("\/api\/(stop|restart|stages)"/, "every button that can end a run asks");
  const from = all.indexOf("  async function actStop("), source = all.slice(from, all.indexOf("\n  }\n", from) + 4);
  // What the server asks, one after the other, then what the person answers.
  const press = async (path, body, runs, answers) => {
    const sent = [], asked = [], said = [];
    const act = async (to, what, okMsg, onError) => {
      sent.push([to, what]);
      const run = runs.shift();
      if (run === undefined) return { ok: true };
      assert.equal(onError({ data: { unplaced: { run, text: `Run ${run} may be another folder's.` } } }), true, "the page asks, no error is shown");
      return null;
    };
    const actStop = vm.runInNewContext(`(${source.trim()})`, { act, confirm: (q) => { asked.push(q); return answers.shift(); }, toast: (t) => said.push(t) });
    return { res: await actStop(path, body, "Stopping"), sent: JSON.parse(JSON.stringify(sent)), asked, said };
  };
  const plain = await press("/api/stop", {}, [], []);
  assert.deepEqual([plain.res, plain.sent, plain.asked], [{ ok: true }, [["/api/stop", {}]], []], "a run of this folder: no question");
  const no = await press("/api/stop", {}, ["12"], [false]);
  assert.deepEqual([no.res, no.sent, no.said], [null, [["/api/stop", {}]], ["Nothing was stopped."]]);
  assert.match(no.asked[0], /Run 12 may be another folder's\.\n\nStop it anyway\?/);
  const yes = await press("/api/restart", { mode: "fresh-folder", plan: "p" }, ["12"], [true]);
  assert.deepEqual(yes.sent[1], ["/api/restart", { mode: "fresh-folder", plan: "p", unplaced_ok: "12" }]);
  assert.match(yes.asked[0], /then start a new attempt\?/);
  for (const [path, open] of [["/api/restart", true], ["/api/stop", false]]) {   // it would start others by now: the box shows them and asks again
    const ui = { restartOpen: false }, act = async (to, what, ok, onError) => { assert.equal(onError({ data: { starts: ["a-r2"] } }), false, "the page shows the reason"); return null; };
    await vm.runInNewContext(`(${source.trim()})`, { act, ui })(path, {}, "Stopping");
    assert.equal(ui.restartOpen, open);
  }
  const other = await press("/api/stop", {}, ["12", "13"], [true, false]);
  assert.deepEqual([other.sent.length, other.asked.length, other.said], [2, 2, ["Nothing was stopped."]], "another run by then: asked again");
});

test("a stop is sent also while an earlier press still waits for its answer", async () => {
  const all = fs.readFileSync(path.resolve(__dirname, "../../skills/ajx/assets/console.js"), "utf8");
  const from = all.indexOf("  async function act("), source = all.slice(from, all.indexOf("\n  }\n", from) + 4), sent = [], page = { inflight: true };
  const act = vm.runInNewContext(`(${source.trim()})`, { ui: page, api: async (to) => { sent.push(to); return {}; }, ownWrite() {}, toast() {}, refresh: async () => {},
    document: { body: { classList: { add() {}, remove() {} } } } });
  await act("/api/again", {});
  await act("/api/stop", {});
  assert.deepEqual(sent, ["/api/stop"]);
  assert.equal(page.inflight, true, "the earlier press still waits");
});

test("Stop looks once more, then asks and stops, also when only the worker of a killed ajx is left", async () => {
  const all = fs.readFileSync(path.resolve(__dirname, "../../skills/ajx/assets/console.js"), "utf8");
  const from = all.indexOf("  async function askStop("), source = all.slice(from, all.indexOf("\n  }\n", from) + 4);
  const press = async (next, left) => {
    const page = { snap: { process: { state: "running" }, words: "old" } }, out = [];
    await vm.runInNewContext(`(${source.trim()})`, { ui: page, setTimeout() {}, ACTIVE: ["checking", "starting", "running", "stopping", "busy"],
      stopWords: (s) => ({ ask: s.words }), leftRunning: () => left, refresh: async () => { page.snap = { process: { state: next }, words: "new" }; },
      confirm: (q) => { out.push(q); return true; }, actStop: (to) => out.push(to), toast: (m) => out.push(m) })();
    return out;
  };
  assert.deepEqual(await press("running", []), ["new", "/api/stop"]);
  assert.deepEqual(await press("idle", [{}]), ["old", "/api/stop"], "its worker runs on");
  assert.deepEqual(await press("checking", []), ["old", "/api/stop"], "a restart waits");
  assert.deepEqual(await press("idle", []), ["Nothing was stopped: AJX is not at work any more. This page shows what is left."]);
});

test("a restart whose new attempt did not start says so until a run starts", () => {
  const journal = (...entries) => ({ journal: { entries: entries.map(([kind, text], i) => ({ n: i + 1, kind, text })) } });
  assert.equal(ui.restartFailed(journal(["job_started"], ["restart_requested"], ["job_finished"])), "");
  assert.equal(ui.restartFailed(journal(["restart_requested"], ["start_blocked", "Did not start: not ready; the readiness check lists what to fix"])),
    "not ready; the readiness check lists what to fix");
  assert.equal(ui.restartFailed(journal(["restart_requested"], ["start_blocked", "Did not start: plan mismatch: you passed aaa, the current plan is bbb"])),
    "the plan changed after you pressed Restart");
  assert.equal(ui.restartFailed(journal(["restart_requested"], ["start_blocked", "Did not start: the plan changed while the new attempt was being set up; nothing was started. Look at the plan, then run again."])),
    "the plan changed after you pressed Restart");
  assert.equal(ui.restartFailed(journal(["start_blocked", "Did not start: x"], ["restart_requested"])), "", "an older refusal is not this restart's");
  assert.equal(ui.restartFailed(journal(["restart_requested"], ["start_blocked", "Did not start: x"], ["job_started"])), "");
  assert.equal(ui.restartFailed(journal(["restart_requested"], ["start_blocked", "Did not start: a run is in progress"], ["start_blocked", "Did not start: not ready"])),
    "not ready", "the restart's own start is the last one refused");
  assert.equal(ui.restartFailed({}), "");
});

test("an attempt's steps are one plain line; their names fold away", () => {
  const names = ["prepare", "execute", "verify", "teardown", "normalize", "narrate", "release", "extract", "measure", "render", "archive"];
  const stages = (status) => names.map((name, i) => ({ name, status: status(name, i) }));
  const line = (status, now = null) => ui.Live.stageLine({ stages: stages(status) }, now);
  assert.equal(line(() => "done"), "All 11 steps done");
  assert.equal(line((n, i) => (i < 2 ? "done" : i === 2 ? "running" : "")), "Stopped at step 3 of 11: verify", "a mark a crashed run left is not progress");
  assert.equal(line((n, i) => (i < 2 ? "done" : i === 2 ? "running" : ""), "verify"), "Step 3 of 11: verify");
  assert.equal(line((n, i) => (i < 1 ? "done" : i === 1 ? "error" : "")), "Step 2 of 11 failed: execute");
  assert.equal(line((n, i) => (i < 4 ? "done" : "")), "4 of 11 steps done");
  assert.equal(line(() => ""), "0 of 11 steps done");
  assert.equal(line((n, i) => (i < 1 ? "done" : i === 1 ? "interrupted" : "")), "Stopped at step 2 of 11: execute", "Stop pressed during the task");
  const stop = (n) => (n === "execute" ? "interrupted" : ["prepare", "teardown", "archive"].includes(n) ? "done" : "");
  assert.equal(line(stop), "Stopped at step 2 of 11: execute", "a real Stop: cleanup and the archive still finish after it");
  assert.equal(line((n) => (n === "verify" ? "error" : stop(n))), "Step 3 of 11 failed: verify", "a failure is said before a stop");
  assert.equal(line((n) => (n === "teardown" ? "interrupted" : stop(n))), "Stopped at step 2 of 11: execute", "the first step that was cut off is the one named");
  assert.equal(line((n, i) => (i === 1 ? "interrupted" : "done")), "10 of 11 steps done (execute was stopped)", "resumed and finished around the step that was stopped");
  assert.equal(ui.Live.stageLine({ stages: [] }, null), "No steps yet");
  const all = fs.readFileSync(path.resolve(__dirname, "../../skills/ajx/assets/console.js"), "utf8");
  assert.ok(all.includes('h("details", { class: "lv-stages", "data-key": "lv-stages-" + hk(r.id) }, h("summary", { "data-key": "lv-stages-sum-" + hk(r.id), text: stageLine(r, now) }), h("div", { class: "pills" }, pills))'),
    "every step name is still on the card, one press away");
  const css = fs.readFileSync(path.resolve(__dirname, "../../skills/ajx/assets/console.css"), "utf8");
  assert.match(css, /\.lv-page \.lv-stages \{/, "the fold has its own class: lv-steps is the lists in the boxes below");
});

test("an editor opens below the tabs row, wherever the page is scrolled", () => {
  const { popRoof } = ui.Coach.plan;
  assert.equal(popRoof(102, 900, 16), 112, "header and tabs stuck at the top: as before");
  assert.equal(popRoof(246.4, 844, 181), 254, "a phone at the very top of the page: the header is not stuck yet, so the tabs sit lower");
  assert.equal(popRoof(139, 900, 16), 147, "a wide page at the very top: the header is taller before it sticks");
  assert.equal(popRoof(null, 844, 16), 112, "no tabs row to measure");
  assert.equal(popRoof(246, 640, 148), 112, "too little room under the tabs for the smallest editor: it keeps clear of the bar, as before");
  assert.equal(popRoof(246, 648, 148), 254, "just enough room");
});

test("on a phone a message sits above the unsaved-changes bar, however tall the bar is", () => {
  // Whether the two overlap is layout, which needs a browser. This holds the rule and the height the page hands it.
  const css = fs.readFileSync(path.resolve(__dirname, "../../skills/ajx/assets/console.css"), "utf8");
  const phone = css.match(/@media \(max-width: 640px\) \{\n(?:  [^\n]*\n)*?  body:has\(#tab-plan:not\(\[hidden\]\) \.cp-bar\) \.toast \{([^}]*)\}/);
  assert.ok(phone, "a phone rule for the message while the Plan tab has its bar");
  assert.match(phone[1], /bottom:\s*calc\(var\(--cp-bar-h, \d+px\) \+ \d+px\)/);
  const js = fs.readFileSync(path.resolve(__dirname, "../../skills/ajx/assets/console.js"), "utf8");
  assert.match(js, /setProperty\("--cp-bar-h", `\$\{P\.barEl\.offsetHeight\}px`\)/, "the page hands the rule the bar's real height");
});

test("the limit row says how much work Start asks for", () => {
  const { totalText, budgetHint } = ui.Coach.plan;
  assert.match(totalText(planModel(["console-demo"])), /^In all: 1 run, at most 5 min of worker time/);
  assert.match(totalText(planModel(["claude-code", "kiro-cli"], "claude-code", { attempts: 3 })), /^In all: 6 runs, at most 30 min/);
  const two = planModel(["claude-code"]);
  two.workers[0].models = ["sonnet", "opus"];
  assert.match(totalText(two), /^In all: 2 runs, at most 10 min/, "one run per compared model");
  assert.match(budgetHint(planModel(["claude-code"])), /Claude Code stops at this amount\. It covers the worker's own run, not the model calls for its journey and report\.$/);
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

test("every plan setting still has its control in the Plan editor", () => {
  // The nothing-lost list of the Plan editor: the control each setting is edited with. A redesign may
  // move a control or fold it away; it may not drop one. This reads the editor's source, so it holds
  // that the control is built, not how the page looks: that needs a browser.
  const all = fs.readFileSync(path.resolve(__dirname, "../../skills/ajx/assets/console.js"), "utf8");
  const from = all.indexOf("const Coach = (() => {"), to = all.indexOf("// ------------------------------------------------------------------ live tab");
  assert.ok(from > 0 && to > from, "the Plan editor module");
  const source = all.slice(from, to);
  const has = (text, what) => assert.ok(source.includes(text), `${what || text} in the Plan editor`);
  for (const control of ['inp("task.prompt"', 'chips("task.materials"', 'inp("task.fixture"', 'sel("task.human"', 'cmdList("task.setup"',
    'inp("run.minutes"', 'inp("run.attempts"', 'inp("run.budget"', 'inp("run.parallel"', 'inp("run.report_minutes"', 'inp("run.workspace"',
    'sel("run.shell"', 'inp("run.output_dir"', 'sel("reporter.cli"', 'inp("reporter.model"', 'sel("reporter.auth"', 'tog("account.on"',
    'inp("account.identity"', 'cmdList("account.preflight"', 'cmdList("account.teardown"',
    // a check
    'inp(p("name")', 'sel(p("type")', 'inp(p("path")', 'inp(p("contains")', 'inp(p("run")', 'inp(p("expect_exit")', 'inp(p("expect_stdout")',
    'sel(p("where")', 'inp(p("url")', 'inp(p("expect_status")', 'inp(p("expect_body")', '"+ Add check"', '"Moved a check"', '"Removed a check"',
    // an environment
    'renameInput(p("id")', 'sel(p("kind")', 'inp(p("image")', 'sel(p("image") + "#pick"', 'sel(p("network")', 'tog(`${p("required")}.${key}`',
    'inp(`${p("limits")}.${key}`', 'inp(p("docker_host")', 'addRow(p("tools")', '"Remove environment"', '"+ Add worker here"',
    '"+ Fresh folder on my machine"', '"+ Fresh profile on my machine"', '"+ Container"', "ondrop:",
    // a worker
    'sel(p("cli")', 'inp(p("model")', 'chips(p("models")', 'sel(p("effort")', 'sel(p("config")', 'sel(p("skills")', 'strList(p("skillPaths")',
    'sel(p("auth")', 'sel(p("env")', '"Remove worker"', '"+ Add worker to compare"', 'draggable:',
    // start, readiness, saving
    '"data-fk": "start"', '"data-key": "cp-accept"', '"I accept these warnings for this run"', '"Check now"', '"What the checks printed"',
    "runAgainBox(s)", '"Undo"', '"Discard"', "onclick: save }", '"Reload"', '"Apply recipe"', '"Show me"', '"Fix: " + i.fix',
    '"View trial.toml"', "advancedCard(s)", "openRaw", "s.plan.short"]) has(control);
  for (const box of ["task", "checks", "run", "reporter", "account", "advanced", "x-in", "x-out"]) has(`row("${box}",`, `the ${box} row`);
  has('row("worker-" + w.id', "a row for each worker");
  has('"data-n": id', "a box for each environment");
});

test("a setting the agent does not take is no difference between two workers", () => {
  const H = (name) => ({ name, clean: name === "codex", ignores: { "cursor-agent": ["effort"], codex: [], adapter: ["model"], plugin: null }[name] });
  const model = (cli, one, two) => ({ workers: [one, two].map((w, i) => ({ id: "w" + i, cli, config: "clean", env: "@local", ...w })),
                                      envs: [{ id: "@local", kind: "folder" }, { id: "fresh", kind: "profile" }] });
  const diffs = (...a) => [...ui.Coach.plan.wdiffs(model(...a), H)];
  assert.deepEqual(diffs("cursor-agent", { effort: "low" }, { effort: "high" }), []);
  assert.deepEqual(diffs("codex", { effort: "low" }, { effort: "high" }), ["effort"]);
  assert.deepEqual(diffs("cursor-agent", { config: "clean" }, { config: "user" }), []);
  assert.deepEqual(diffs("codex", { config: "clean" }, { config: "user" }), ["config"]);
  assert.deepEqual(diffs("cursor-agent", { effort: "low", model: "a" }, { effort: "high", model: "b" }), ["model"]);
  assert.deepEqual(diffs("adapter", { model: "a" }, { model: "b" }), []);
  const args = { extra: { args: ["--model", "{model}"] } };
  assert.deepEqual(diffs("adapter", { model: "a", ...args }, { model: "b", ...args }), ["model"], "the cell's own args use it");
  assert.equal(ui.Coach.plan.unread({ cli: "adapter" }, "model", H), true);
  assert.equal(ui.Coach.plan.unread({ cli: "adapter", ...args }, "model", H), false);
  assert.deepEqual(diffs("codex", { extra: { note: 1 } }, { extra: { note: 2 } }), []);
  assert.deepEqual(diffs("plugin", { extra: { note: 1 } }, { extra: { note: 2 } }), ["extra"], "a plugin may read its own keys");
});

test("the clean item never says a worker starts clean when its agent cannot", () => {
  // What plan_options.harnesses[].clean says: the adapter's own answer, as in ajx doctor and run.json.
  const CAN = { "claude-code": true, codex: true, "console-demo": true, "with-clean-args": true };
  const H = (name) => ({ name, label: name, installed: true, clean: !!CAN[name] });
  const { cleanItem, ownSetup } = ui.Coach.plan;
  const model = (...workers) => ({
    workers: workers.map(([id, cli, config, env, profile]) => ({ id, cli, config: config || "clean", env: env || "@local", profile: profile || "" })),
    envs: [{ id: "@local", kind: "folder" }, { id: "fresh", kind: "profile" }, { id: "box", kind: "container" }],
  });
  for (const cli of ["claude-code", "codex", "with-clean-args"]) {
    const ok = cleanItem(model(["a", cli]), H);
    assert.equal(ok.st, "ok", cli);
    assert.match(ok.w, /No worker loads your personal skills, settings or MCP servers\./);
    const own = cleanItem(model(["a", cli, "user"]), H);
    assert.equal(own.st, "warn");
    assert.equal(own.fix, "Start clean");
    const after = model(["a", cli, "user"]);
    own.fn(after);
    assert.equal(cleanItem(after, H).st, "ok", "the button fixes what it names");
  }
  for (const cli of ["kiro-cli", "gemini-cli", "cursor-agent", "copilot-cli", "an-adapter", "not-in-the-list"]) {
    for (const config of ["clean", "user"]) {
      const m = model(["k", cli, config]), item = cleanItem(m, H);
      assert.equal(item.st, "warn", `${cli} ${config}`);
      assert.match(item.w, new RegExp(`“k” \\(${cli}\\) cannot start clean on your machine`));
      assert.doesNotMatch(item.w, /No worker loads/);
      assert.equal(item.fix, undefined, "no button: no setting on this worker makes it clean");
      assert.equal(item.fn, undefined);
      assert.equal(item.show, "worker-k");
      assert.equal(ownSetup(m, m.workers[0], H), true, "the worker's tag says the same");
    }
    for (const env of ["fresh", "box"]) {
      const m = model(["k", cli, "clean", env]);
      assert.equal(cleanItem(m, H).st, "ok", `${cli} in ${env}: a fresh home`);
      assert.equal(ownSetup(m, m.workers[0], H), false);
    }
    const profiled = model(["k", cli, "clean", "@local", "plain"]);
    assert.equal(cleanItem(profiled, H).st, "ok", "an agent profile brings its own fresh home, as ajx validate says");
  }
  // An agent profile excuses only "cannot start clean": a worker that asks for the person's setup still gets the warning and its fix.
  const asked = model(["a", "claude-code", "user", "@local", "plain"]), still = cleanItem(asked, H);
  assert.equal(still.st, "warn");
  assert.equal(still.fix, "Start clean");
  assert.equal(ownSetup(asked, asked.workers[0], H), true);
  still.fn(asked);
  assert.equal(cleanItem(asked, H).st, "ok");
  const mixed = model(["a", "claude-code"], ["k", "kiro-cli"]), one = cleanItem(mixed, H);
  assert.equal(one.st, "warn");
  assert.match(one.w, /“k” \(kiro-cli\)/);
  assert.doesNotMatch(one.w, /“a”/);
  assert.equal(one.fix, undefined);
  assert.equal(ownSetup(mixed, mixed.workers[0], H), false);
  const both = model(["a", "claude-code", "user"], ["k", "kiro-cli", "user"]), two = cleanItem(both, H);
  assert.match(two.w, /“k” \(kiro-cli\) cannot start clean/);
  assert.match(two.w, /“a” uses your normal setup/);
  assert.equal(two.fix, "Start “a” clean", "the button names the one worker it can change");
  two.fn(both);
  assert.equal(both.workers[0].config, "clean");
  assert.equal(both.workers[1].config, "user", "untouched: clean would not be true for it");
  const left = cleanItem(both, H);
  assert.equal(left.st, "warn", "still not in order after the button");
  assert.equal(left.fix, undefined);

  // Nothing else on the page calls such a worker clean.
  const all = fs.readFileSync(path.resolve(__dirname, "../../skills/ajx/assets/console.js"), "utf8");
  assert.equal(all.split('["clean", "g"]').length, 2, "one green clean tag");
  assert.match(all, /ownSetup\(m, w\) \? \["your setup", "a"\] : \["clean", "g"\]/, "the green tag asks the same rule");
  assert.equal(all.split("Clean: without your skills, settings and MCP servers").length, 2);
  assert.match(all, /k === "folder" && !hh\.clean && !w\.profile\s*\? F\("Starting setup", h\("div"/, "no clean choice is offered where it would not be true");
});

// The boot part, which the renderer tests above cut off: how a page gets its key.
async function boot(hash, stored, session) {
  const file = path.resolve(__dirname, "../../skills/ajx/assets/console.js");
  const calls = [], kept = { ...stored }, plan = new Node("section");
  plan.replaceChildren = (...kids) => { plan.children = kids; };
  const location = { hash, pathname: "/", search: "" };
  vm.runInNewContext(fs.readFileSync(file, "utf8"), {
    Node, URLSearchParams, location, addEventListener() {},
    sessionStorage: { getItem: (k) => kept[k] ?? null, setItem: (k, v) => { kept[k] = v; } },
    history: { replaceState: () => { location.hash = ""; } },
    document: { createElement: (tag) => new Node(tag), createTextNode: (text) => new Node("#text", text),
                querySelectorAll: () => [], getElementById: () => plan },
    fetch: (url, init) => {
      calls.push([url, init.headers["X-AJX-Token"], init.body]);
      if (url !== "/api/session") return new Promise(() => {});  // the first state never comes: no drawing here
      return Promise.resolve({ ok: session.status === 200, status: session.status, json: async () => session.body });
    },
  }, { filename: file, timeout: 1000 });
  await new Promise(setImmediate);
  return { calls, kept, text: plan.textContent, hash: location.hash };
}

test("a one-time link is traded for the key, which the tab keeps", async () => {
  const page = await boot("#ticket=once", {}, { status: 200, body: { ok: true, token: "synthetic" } });
  assert.deepEqual(page.calls, [["/api/session", "", '{"ticket":"once"}'], ["/api/state", "synthetic", undefined]]);
  assert.equal(page.kept["ajx-console-token"], "synthetic");
  assert.equal(page.hash, "");
});

test("a used link says so, and a page without any link names the command", async () => {
  const used = await boot("#ticket=once", {}, { status: 410, body: {} });
  assert.match(used.text, /was used already.*ajx console open.*ajx console stop/s);
  assert.equal(used.calls.length, 1);
  const refused = await boot("#ticket=once", {}, { status: 403, body: {} });  // a wrong host name, say: the ticket is still good
  assert.doesNotMatch(refused.text, /used already/);
  assert.equal(refused.hash, "#ticket=once");
  const none = await boot("", {}, { status: 200, body: {} });
  assert.match(none.text, /Open the link printed by ajx console/);
  assert.equal(none.calls.length, 0);
});

test("the printed link and a reload use the key as it is", async () => {
  for (const [hash, stored] of [["#token=synthetic", {}], ["", { "ajx-console-token": "synthetic" }]]) {
    const page = await boot(hash, stored, { status: 200, body: { ok: true } });
    assert.deepEqual(page.calls.map((c) => c.slice(0, 2)), [["/api/session", "synthetic"], ["/api/state", "synthetic"]]);
    assert.equal(page.hash, "");
  }
});

test("an export line and its question belong to the attempt they are about", () => {
  const run = (at) => ({ id: "demo-r1", complete: true, execute: { started_at: at }, kept_pages: ["asks.earlier.md"] });
  const s = (dir) => ({ output: { dir }, process: { state: "idle" } });
  const text = (dir, at) => ui.exportRow(s(dir), run(at)).filter(Boolean).map((n) => n.textContent).join("|");
  ui.pageState.exports["/out|demo-r1|T1"] = { dest: "/out/share/demo-r1", files: ["share/demo-r1/asks.md"] };
  assert.match(text("/out", "T1"), /Exported to \/out\/share\/demo-r1/);
  assert.doesNotMatch(text("/out-2", "T2"), /Exported to/);
  assert.match(text("/out-2", "T2"), /asks\.earlier\.md/);
  ui.pageState.exportAsks["/out|demo-r1|T1"] = [{ name: "report.html", sha256: "a" }, { name: "asks.md", sha256: "b" }];
  assert.match(text("/out", "T1"), /Did you change report\.html and asks\.md\?/);
  assert.doesNotMatch(text("/out-2", "T2"), /Did you change/);
});

test("what ajx export said beside its list of files stands under the button", () => {
  const s = { output: { dir: "/out" }, process: { state: "idle" } }, r = { id: "demo-r1", complete: true, execute: { started_at: "T1" } };
  const box = (said) => {
    ui.pageState.exportAsks = {};
    ui.pageState.exports["/out|demo-r1|T1"] = { dest: "~/share/demo-r1", files: ["share/demo-r1/asks.md"], output: "/out/share/demo-r1\n  asks.md\nreplacements: 2 x <home>\n" + said };
    return ui.exportRow(s, r).filter(Boolean).find((n) => n.attributes["data-key"] === "export-notes-demo-r1");
  };
  const review = "Review before sharing: exported reports still contain the agent's commands.\n";
  assert.equal(box(review), undefined);
  const said = box("note: asks.md: changed after ajx wrote it\n" + review + "NOTE What was taken out can be back: `grep -rlF x /out` names it.\nA line of a newer ajx\n");
  assert.equal(said.attributes.role, "alert");
  assert.match(said.textContent, /asks\.md: changed after.*What was taken out can be back: grep -rlF x \/out names it\..*A line of a newer ajx/);
  assert.doesNotMatch(said.textContent, /replacements|Review before|NOTE/);
});

test("a task that changed on disk while a person typed has no plain Save", () => {
  const s = (sha256, text) => ({ locks: {}, trial: { cells: [], prompt: { text, sha256, short: "task-prompt.md" } } });
  Object.assign(ui.pageState.drafts, { prompt: "mine", promptBase: "one" });
  const card = (snap) => ui.promptCard(snap);
  const actions = (node) => node.children.find((n) => n.attributes.id === "prompt-actions");
  assert.equal("hidden" in actions(card(s("one", "first"))).attributes, false);
  const moved = card(s("two", "theirs"));
  assert.equal("hidden" in actions(moved).attributes, true);
  assert.match(moved.textContent, /changed somewhere else while you typed\. Your text is still in the box/);
  delete ui.pageState.drafts.prompt;
});

test("a command field never is a one-line input", () => {
  // A one-line field turns a pasted line break into a space: another command.
  const source = fs.readFileSync(path.resolve(__dirname, "../../skills/ajx/assets/console.js"), "utf8");
  for (const field of ['inp(`${path}.${i}.run`, { cmd: 1', 'inp(p("run"), { cmd: 1', 'inp("account.identity", { cmd: 1', '{ cmd: 1, label: "Added a command" }'])
    assert.ok(source.includes(field), field);
  assert.ok(source.indexOf("o.check(v) : null };  // before") < source.indexOf("if (v) push(P.cur, v);"), "a typed name is not compared with itself");
  assert.match(source, /if \(o\.cmd\) o = \{ mono: 1, area: 1,/);
  assert.match(source, /h\(o\.cmd \? "textarea" : "input"/);
});

test("a held cleanup shows its steps, and the button that goes on is the last, also when a check waits too", () => {
  for (const stages of ["teardown,render", "verify,teardown,render", "verify,teardown,release,render,archive"]) {
    const r = { ...run(null), id: "a-r1", stages: [{ name: "teardown", status: "done", at: "2026-01-01T00:00:00Z" }], teardown_held: "why",
      held_steps: { first: ["Look at that change"], others: [] }, recovery: [{ stages, label: "Go on", command: "ajx run" }] };
    const box = ui.heldBox(snapshot(), r);
    assert.ok(box, stages);
    assert.match(box.textContent, /Look at that change[^]*Go on$/);
  }
  assert.equal(ui.heldBox(snapshot(), { ...run(null), teardown_held: "why", held_steps: { first: ["x"], others: [] }, recovery: [{ stages: "release,render" }] }), null);
});
