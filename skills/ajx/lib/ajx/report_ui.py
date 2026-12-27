"""Offline HTML views of the same asks, narrative, and recorded event evidence."""

import html
import json
import re
from urllib.parse import quote

from . import __version__, envcheck, inputfiles, kept, mdlite, project_files
from .evidence import both_ends
from .util import SKILL_ROOT, now, seconds_between

# Same vocabulary as references/vocabulary.md. Labels are observations, not severity scores.
LABELS = {
    "Wall": ("🧱", "bad"), "Roadblock": ("🚧", "bad"), "Detour": ("↩️", "warn"),
    "Wait": ("⏳", "warn"), "Dead End": ("🚫", "bad"), "Fork": ("🔀", "warn"),
    "Wrong Turn": ("❓", "warn"), "Misdirection": ("🔴", "bad"), "Blind Spot": ("👁️", "warn"),
    "Gate": ("🚪", "warn"), "Trust Decision": ("🧭", "info"), "Cost": ("💸", "info"),
    "Delight": ("✅", "good"),
}
STATUSES = {
    "verified_defect": ("Verified defect", "bad"), "observed_friction": ("Observed friction", "warn"),
    "untested_risk": ("Untested risk", "info"), "feature_request": ("Feature request", "info"),
    "succeeded": ("Verified success", "good"), "partial": ("Partially verified", "warn"),
    "failed": ("Verification failed", "bad"), "not_run": ("Not verified", "warn"),
    "worker_failed": ("Not verified: the worker failed", "warn"), "check_cut": ("Not verified: the last check has not finished", "warn"),
}
JOURNEY_PAGE_MAX = 200000   # characters of the account on the journey page
EVENT_ID = re.compile(r"^E-\d{3,}$")


def esc(value):
    return html.escape(str(value if value is not None else ""), quote=True)


def number(value):
    if value is None:
        return "Unavailable"
    if isinstance(value, (int, float)):
        return f"{value:,.6g}" if isinstance(value, float) else f"{value:,}"
    return str(value)


def duration(value):
    if value is None:
        return "Unavailable"
    return f"{int(value // 60)}m {int(value % 60):02d}s" if value >= 60 else f"{value:g}s"


def badge(text, tone=""):
    return f'<span class="badge {esc(tone)}">{esc(text)}</span>'


def status(value):
    text, tone = STATUSES.get(value, (value or "Unknown", ""))
    return badge(text, tone)


def in_doubt(count):
    """What stands beside a verdict when so many of its checks have a note that makes their answer doubtful."""
    return " " + badge(f"{count} check(s) in doubt", "warn") if count else ""


def verdict(outcome, auth_errors):
    """The badge for a verified outcome. Checks that hit credential errors measured ajx's access: neither a
    pass nor a failure is shown for them."""
    return badge("Not verified: credential errors", "warn") if auth_errors else status(outcome)


def labels(names):
    return "".join(badge(f"{LABELS[n][0]} {n}", LABELS[n][1]) for n in names if n in LABELS)


def event_links(refs, prefix="pretty-journey.html"):
    return " ".join(f'<a class="mono" href="{esc(prefix)}#{ref}">{ref}</a>'
                    for ref in dict.fromkeys(refs or []) if isinstance(ref, str) and EVENT_ID.fullmatch(ref))


def page(title, body, subtitle="", view="report", example=False):
    css = (SKILL_ROOT / "assets" / "report.css").read_text(encoding="utf-8")
    js = (SKILL_ROOT / "assets" / "report.js").read_text(encoding="utf-8")
    navigation = ([("index.html", "Compare runs", "matrix"), ("matrix.md", "Markdown", "markdown"),
                   ("matrix.json", "Data", "data")] if view == "matrix" else
                  [("report.html", "Product asks", "report"), ("pretty-journey.html", "Agent journey", "journey"),
                   ("../../index.html", "Compare runs", "matrix"), ("asks.md", "Markdown asks", "markdown"),
                   ("run.json", "Run data", "data")])
    nav = "".join(f'<a href="{href}"' + (' aria-current="page"' if key == view else "") + f'>{label}</a>'
                  for href, label, key in navigation)
    demo = ('<div class="example"><strong>Fictional example.</strong> All events, versions, costs, and '
            'outcomes below are synthetic. This is a report demonstration, not a product or agent benchmark.</div>') if example else ""
    generated = "Synthetic example" if example else "Generated " + now()
    return f"""<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; img-src data:; base-uri 'none'; form-action 'none'">
<title>{esc(title)}</title><style>{css}</style></head><body>
<a class="skip" href="#content">Skip to report</a>
<aside class="rail"><a class="brand" href="{'index.html' if view == 'matrix' else '../../index.html'}">AJX<small>Agent Journey Experience</small></a>
<nav aria-label="Report views">{nav}</nav><p class="rail-note">Follow an ask to its evidence.<br>Measured costs are facts. Estimated savings are guesses.</p></aside>
<main id="content"><header class="page-head"><h1>{esc(title)}</h1><p class="subtitle">{esc(subtitle)}</p></header>
{demo}{body}
<footer class="page-footer">AJX {__version__}. {esc(generated)}. Recorded costs describe the observed run.
Provider prices are estimates. Estimated savings are guesses, not measurements. A missing measurement is not filled in.
This report opens offline and makes no network requests.</footer></main><script>{js}</script></body></html>"""


NOT_RECORDED = "Not recorded"


def _usage_note(status_text):
    """The usage status worth showing beside a missing token count: nothing when it only says "unavailable"."""
    return "" if str(status_text or "unavailable").lower() == "unavailable" else status_text


def _duration_or(value, missing=NOT_RECORDED):
    return missing if value is None else duration(value)


def _number_or(value, missing=NOT_RECORDED):
    return missing if value is None else number(value)


def _pair_or(first, second, missing=NOT_RECORDED):
    """"3 / 1"; a dash for the one part with no record; `missing` when neither was recorded."""
    return missing if first is None and second is None else f'{_number_or(first, "—")} / {_number_or(second, "—")}'


def summary_strip(run, summary):
    elapsed, tokens = summary.get("elapsed_seconds"), summary.get("output_tokens")
    items = [
        ("Task outcome", verdict(run.get("task_outcome_verified"), run.get("checks_with_auth_errors")) + in_doubt(envcheck.in_doubt(run)), run.get("verification_scope") or "No verification recorded"),
        ("Product version", esc(run.get("product", {}).get("version") or NOT_RECORDED), run.get("product", {}).get("name")),
        ("Task time", esc(_duration_or(elapsed)), "From task start to task end"),
        ("Output tokens", esc(_number_or(tokens)),
         _usage_note(summary.get("usage_status")) if tokens is None else summary.get("usage_status") or "Coverage unavailable"),
    ]
    return '<dl class="summary-strip">' + "".join(
        f"<div><dt>{esc(k)}</dt><dd>{v}<small>{esc(note)}</small></dd></div>" for k, v, note in items) + "</dl>"


def _record(value):
    return value if isinstance(value, dict) else {}


def _value(value):
    if value is None or value == "":
        return "unknown"
    if isinstance(value, (dict, list, bool)):
        return json.dumps(value, ensure_ascii=False, sort_keys=True)
    return str(value)


def plain(value):
    """A recorded value as reading text: "a, b" for lists, yes/no for booleans."""
    if isinstance(value, bool):
        return "yes" if value else "no"
    if isinstance(value, (list, tuple)):
        return ", ".join(plain(item) for item in value) or "none"
    return _value(value)


def _profile_name(record):
    return record.get("profile_id") or record.get("id") or record.get("name")


def _profile_label(record):
    actual, declared = _profile_name(record), record.get("declared_profile_id")
    if actual:
        return f"{actual} (declared: {declared})" if declared and actual != declared else str(actual)
    declared = declared or _profile_name(_record(record.get("plan")))
    return f"{declared} (declared only)" if declared else "unknown"


def extension_entries(configuration, kind):
    """Accept named selections and resolved entries without inferring their states."""
    section = configuration.get(kind)
    if isinstance(section, dict):
        entries = next((section[key] for key in ("entries", "items", "selected", "enabled")
                        if isinstance(section.get(key), (list, dict))), [])
    else:
        entries = section if isinstance(section, list) else []
    if isinstance(entries, dict):
        return [dict(_record(value), name=name) for name, value in entries.items()]
    return [entry if isinstance(entry, dict) else {"name": str(entry)} for entry in entries]


def extension_summary(configuration, kind):
    section = _record(configuration.get(kind))
    mode = section.get("mode", configuration.get(kind + "_mode"))
    selected = next((section[key] for key in ("selected", "enabled")
                     if isinstance(section.get(key), list)), None)
    entries = selected if selected is not None else extension_entries(configuration, kind)
    names = [_value(entry.get("name") or entry.get("id")) if isinstance(entry, dict) else str(entry)
             for entry in entries]
    return _value(mode) + ("; " + ", ".join(names) if names else
                          ("; selection unknown" if mode in ("selected", "snapshot") else ""))


def cleanup_status(cleanup):
    return _value(cleanup.get("status")) if isinstance(cleanup, dict) else _value(cleanup)


def _no_environment(run):
    """True when the run worked in a plain local folder: no environment record, no cleanup record, the local runner."""
    return (run.get("environment_cleanup") is None and run.get("execution_environment") in (None, {})
            and _record(run.get("runner")).get("type") == "local")


def run_cleanup_status(run):
    """The cleanup status of a run; a run in a plain local folder has nothing to release."""
    return "not needed" if _no_environment(run) else cleanup_status(run.get("environment_cleanup"))


def cleanup_problem(cleanup):
    record = _record(cleanup)
    failed = record.get("failed")
    return (cleanup_status(cleanup).lower() in (
        "failed", "error", "auth_errors", "skipped", "not_run", "not run", "timeout", "timed_out", "partial")
        or record.get("ok") is False or record.get("confirmed") is False
        or bool(record.get("errors")) or (isinstance(failed, (int, float)) and failed > 0))


def configuration_values(run):
    environment = _record(run.get("execution_environment"))
    configuration = _record(run.get("agent_configuration"))
    backend = environment.get("backend")
    if backend is not None:
        backend = f"{_value(backend)} (reported)"
    elif _record(environment.get("plan")).get("backend") is not None:
        backend = f"{_value(environment['plan']['backend'])} (declared only)"
    elif _record(run.get("runner")).get("type"):
        backend = f"{run['runner']['type']} (legacy runner; capabilities unknown)"
    return [
        ("Environment profile", _profile_label(environment)),
        ("Backend", backend or "unknown"),
        ("Agent profile", _profile_label(configuration)),
        ("Skills mode / selection (declared)", extension_summary(configuration, "skills")),
        ("Plugins mode / selection (declared)", extension_summary(configuration, "plugins")),
        ("Hooks mode / selection (declared)", extension_summary(configuration, "hooks")),
        ("Environment cleanup", run_cleanup_status(run)),
    ]


def profile_limitations(run):
    notes = []
    environment = _record(run.get("execution_environment"))
    configuration = _record(run.get("agent_configuration"))
    sources = [("execution environment", environment),
               ("environment plan", _record(environment.get("plan"))),
               ("agent configuration", configuration),
               ("environment cleanup", _record(run.get("environment_cleanup")))]
    sources += [(kind, _record(configuration.get(kind))) for kind in ("skills", "plugins", "hooks")]
    for label, record in sources:
        limitations = record.get("limitations")
        for note in limitations if isinstance(limitations, list) else [limitations] if limitations else []:
            notes.append(f"{label}: {_value(note)}")
    if environment and not environment.get("capabilities"):
        notes.append("execution environment: capability coverage unknown")
    return list(dict.fromkeys(notes))


def profile_links(run, prefix=""):
    artifacts = _record(run.get("artifacts"))
    # Only known local artifacts are linkable; manifest strings never become URLs.
    return " ".join(f'<a href="{esc(prefix + filename)}">{label}</a>' for key, filename, label in (
        ("environment", "environment.json", "Environment evidence"),
        ("agent_configuration", "agent-configuration.json", "Agent configuration manifest"))
        if artifacts.get(key) == filename)


def _split_unknown(values):
    """Recorded (label, value) pairs, and the labels whose value is unknown: those are named once, together."""
    return ([(label, value) for label, value in values if value != "unknown"],
            [label for label, value in values if value == "unknown"])


def configuration_overview(run):
    known, unknown = _split_unknown(configuration_values(run)[:4])
    parts = [f"{label}: {value}" for label, value in known]
    if unknown:
        parts.append(f"{NOT_RECORDED}: {', '.join(unknown)}")
    text = " · ".join(parts)
    return f'<p class="small">{esc(text)}. <a href="#configuration">Configuration and coverage</a></p>'


def capability_rows(record, scope):
    capabilities = record.get("capabilities")
    if isinstance(capabilities, dict):
        items = capabilities.items()
    elif isinstance(capabilities, list):
        items = [(entry.get("name") or entry.get("id") or "unnamed", entry)
                 if isinstance(entry, dict) else (str(entry), None) for entry in capabilities]
    else:
        return []
    rows = []
    for name, value in items:
        entry = _record(value)
        enforcement = entry.get("enforcement", entry.get("state", entry.get("status")))
        if not entry and isinstance(value, str):
            enforcement = value
        if enforcement not in ("enforced", "observed-only", "observed_only", "unsupported", "unknown", "declared"):
            enforcement = "unknown"
        rows.append((f"{scope}: {name}", _value(entry.get("declared")),
                     str(enforcement).replace("_", "-"), _value(entry.get("observed", entry.get("observations"))),
                     _value(value)))
    return rows


EXTENSION_HEADINGS = ("Category / entry", "Version / content hash", "Installed", "Discoverable", "Enabled",
                      "Loaded into context", "Invoked / executed")


def extension_state_rows(configuration):
    rows = []
    for kind in ("skills", "plugins", "hooks", "uncontrolled_sources"):
        for entry in extension_entries(configuration, kind):
            states = _record(entry.get("states"))

            def state_value(*keys):
                for key in keys:
                    if key in states:
                        return _value(states[key])
                    if key in entry:
                        return _value(entry[key])
                return "unknown"

            identity = _value(entry.get("name") or entry.get("id"))
            revision = entry.get("content_hash") or entry.get("content_sha256") or entry.get("sha256") or entry.get("hash")
            rows.append([f"{kind.replace('_', ' ')}: {identity}", f"{_value(entry.get('version'))} / {_value(revision)}",
                         state_value("installed"), state_value("discoverable"), state_value("enabled"),
                         state_value("loaded_into_context", "loaded"), state_value("invoked", "executed")])
    return rows


def profile_coverage(run):
    rows = capability_rows(_record(run.get("execution_environment")), "Environment")
    rows += capability_rows(_record(run.get("agent_configuration")), "Agent adapter")
    descriptions = []
    for name, declared, enforcement, observed, detail in rows:
        description = f"{name}: declared: {declared}; enforcement: {enforcement}; observed: {observed}"
        if declared == enforcement == observed == "unknown" and detail != "unknown":
            description = f"{name}: reported: {detail}; enforcement: unknown; observed: unknown"
        descriptions.append(description)
    return "; ".join(descriptions) or "Capability coverage unknown"


def configuration_section(run):
    environment = _record(run.get("execution_environment"))
    configuration = _record(run.get("agent_configuration"))
    # Cleanup has a badge of its own further down, so an unknown cleanup is not named in the shared line too.
    every = configuration_values(run)
    values, unknown = _split_unknown(every[:6])
    if every[6][1] != "unknown":
        values.append(every[6])
    out = ['<section class="section" id="configuration"><h2>Execution environment and agent configuration</h2>',
           '<div class="panel"><dl class="detail-grid">' + "".join(
               f'<div><dt>{esc(label)}</dt><dd>{esc(value)}</dd></div>' for label, value in values) + "</dl>"
           + (f'<p class="small muted">{NOT_RECORDED} for this run: {esc(", ".join(unknown))}.</p>' if unknown else ""),
           '<p class="small">Declared means the setting was asked for. Enforced means a control for it was reported. '
           'Observed means a recorded check or telemetry showed it. What has no evidence stays unknown. '
           'A private HOME or isolated harness configuration is not a filesystem sandbox.</p>',
           f'<div class="links">{profile_links(run)}<a href="run.json">Complete run evidence</a></div></div>']
    capabilities = capability_rows(environment, "Environment") + capability_rows(configuration, "Agent adapter")
    out.append('<h3>What could be enforced and observed</h3>')
    if capabilities:
        headings = ("Capability", "Declared", "Enforcement", "Observed", "Recorded detail / scope")
        out.append('<div class="table-wrap"><table><thead><tr>' + "".join(
            f'<th scope="col">{heading}</th>' for heading in headings) + "</tr></thead><tbody>")
        out += ["<tr>" + "".join(f"<td>{esc(value)}</td>" for value in row) + "</tr>" for row in capabilities]
        out.append("</tbody></table></div>")
    else:
        out.append('<p class="muted">Unknown: no capability report was recorded.</p>')
    out.append('<h3>Skills, plugins, hooks and other sources</h3><p class="small">A selection or enabled state does not prove use. '
               'Installed, discoverable, and enabled are recorded configuration states. Loaded into context and '
               'invoked / executed require their own telemetry; missing states remain unknown, not false.</p>')
    states = extension_state_rows(configuration)
    if states:
        out.append('<div class="table-wrap"><table><thead><tr>' + "".join(
            f'<th scope="col">{heading}</th>' for heading in EXTENSION_HEADINGS) + "</tr></thead><tbody>")
        out += ["<tr>" + "".join(f"<td>{esc(value)}</td>" for value in row) + "</tr>" for row in states]
        out.append("</tbody></table></div>")
    else:
        out.append('<p class="muted">No extension entries recorded. Loaded / invoked telemetry is unknown.</p>')
    notes = profile_limitations(run)
    if notes:
        out.append('<h3>Profile limitations</h3><ul>' + "".join(f"<li>{esc(note)}</li>" for note in notes) + "</ul>")
    cleanup = run.get("environment_cleanup")
    out.append('<h3>Environment cleanup</h3>' + badge(run_cleanup_status(run), "bad" if cleanup_problem(cleanup) else ""))
    if cleanup is not None:
        out.append(f'<pre>{esc(json.dumps(cleanup, indent=2, ensure_ascii=False))}</pre>')
    elif _no_environment(run):
        out.append('<p class="small">No environment was recorded for this run and its recorded runner is local, a plain local folder, so AJX had nothing to release.</p>')
    out.append('<p class="small">Environment release is separate from task teardown and task verification.</p></section>')
    return "".join(out)


def environment_cleanup_notice(run, prefix=""):
    if not cleanup_problem(run.get("environment_cleanup")):
        return ""
    return ('<div class="notice bad"><strong>Environment cleanup not confirmed.</strong> '
            f'{esc(cleanup_status(run.get("environment_cleanup")))}. Owned resources may still exist. '
            f'<a href="{esc(prefix)}run.json">Inspect environment cleanup</a>.</div>')


def simulated_notice(run):
    """A harness that calls no model reports the model "simulated" and says so in a limitation
    that starts with "Simulated"; show that limitation first."""
    if _record(run.get("agent")).get("model_id") != "simulated":
        return ""
    notes = run.get("limitations")
    notes = [note for note in notes if isinstance(note, str) and note.startswith("Simulated")] if isinstance(notes, list) else []
    return f'<div class="notice"><strong>Simulated run.</strong> {esc(" ".join(notes))}</div>' if notes else ""


def _hand_notice(teardown):
    note = envcheck.not_run(teardown)
    return f'<div class="notice warn"><strong>Cleaned up by hand:</strong> {esc(note)}.</div>' if note else ""


def review_notice(run, data):
    out = [simulated_notice(run), changed_notice(run.get("changed_since_this_run")), project_notice(run.get("project_folder"))]
    stages, told = run.get("stages") or {}, run.get("journey_provenance") not in (None, "unavailable")
    if told and stages.get("narrate") in ("error", "interrupted"):
        out.append('<div class="notice bad"><strong>The last try to tell the journey did not end well.</strong> '
                   'The journey shown is the one of before.</div>')
    if run.get("review_status") == "incomplete" and not (told and data.get("extraction_status") == "ok"):
        out.append('<div class="notice bad"><strong>Review incomplete.</strong> The journey or extraction is missing. '
                   'The number of asks cannot establish a clean result.</div>')
    if data.get("extraction_status") != "ok":
        out.append(f'<div class="notice bad"><strong>Extraction did not complete.</strong> '
                   f'{esc(data.get("extraction_status") or "No extraction recorded")}. '
                   'Regenerate extraction before using this register to prioritize fixes.</div>')
    elif data.get("later_extraction"):
        out.append('<div class="notice bad"><strong>The last extraction did not end well.</strong> '
                   'The asks shown are those of an earlier extraction.</div>')
    if (run.get("teardown") or {}).get("status") in ("failed", "auth_errors", "skipped", "unfinished"):
        out.append('<div class="notice bad"><strong>Cleanup not confirmed.</strong> Resources may still exist. '
                   'Inspect this run’s <a href="teardown.json">teardown record</a>.</div>')
    else:
        out.append(_hand_notice(run.get("teardown")))
    return "".join(out) + environment_cleanup_notice(run)


def project_notice(record):
    """What changed in the person's own folder during the attempt, or that ajx could not look."""
    note, now = _command_shown(project_files.note(record)), kept.now_of([record])
    if not now.lines:
        return f'<div class="notice">{note}</div>' if note else ""
    steps = ""
    for line in now.lines:
        own = now.command and line.endswith(f" `{now.command}`.")
        steps += f"<li>{_command_shown(line[:-len(now.command) - 4])}" \
                 f'<div class="command"><code>{esc(now.command)}</code><button type="button" class="copy">Copy</button></div></li>' if own else f"<li>{_command_shown(line)}</li>"
    return f'<div class="notice bad"><strong>Your own files changed during this attempt</strong><ol>{steps}</ol><p class="small">{note}</p></div>'


def _command_shown(note):
    code = r"`([^`]*)`(?=[ .,:]|\Z)"
    if note.count("`") != 2 * len(re.findall(code, note)):  # a path can hold one itself: then the words stay as they are
        return esc(note)
    return re.sub(code, r"<code>\1</code>", esc(note))


def changed_notice(files):
    if not files:
        return ""
    if str(files).startswith(inputfiles.NOT_KNOWN):
        return f'<div class="notice bad">{esc(files)}</div>'
    return (f'<div class="notice bad"><strong>{inputfiles.CHANGED_SINCE}</strong> {esc(files)}. '
            f'{inputfiles.CHANGED_SINCE_HELP}</div>')


def empty_register(data):
    if data.get("extraction_status") != "ok":
        text = "No usable ask register. Extraction is incomplete; this is not a clean result."
    elif data.get("no_obstacles_observed"):
        text = "No obstacles observed in this task. The evidence supports an empty register for this run."
    else:
        text = "No asks returned, but no-obstacles-observed was not confirmed. Review the extraction."
    return f'<div class="empty">{esc(text)}</div>'


def ask_card(ask, index, prefix="", compact=False):
    measured = ask.get("measured") or {}
    aid = str(ask.get("id") or f"ASK-{index + 1:03d}")
    fragment = quote(aid, safe="")
    target = f"{prefix}report.html#{fragment}" if prefix else f"#{fragment}"
    refs = event_links(ask.get("event_refs"), prefix + "pretty-journey.html")
    tags = f'<div class="badges">{status(ask.get("evidence_status"))}{labels(ask.get("labels") or [])}</div>'
    search_kinds = "|".join([ask.get("evidence_status") or "", *(ask.get("labels") or [])])
    attrs = (f'data-item data-order="{index}" data-kinds="{esc(search_kinds)}" '
             f'data-span="{esc(measured.get("span_seconds"))}" data-tokens="{esc(measured.get("output_tokens"))}" '
             f'data-calls="{esc(measured.get("tool_calls"))}" data-failed="{esc(measured.get("failed_tool_calls"))}"')
    title = f'<a href="{esc(target)}">{esc(ask.get("title") or "Untitled ask")}</a>'
    if compact:
        # A missing token count is said once for the run, not on every ask.
        costs = [f"{esc(text)} {unit}" for text, unit in (
            (_duration_or(measured.get("span_seconds"), None), "span"), (_number_or(measured.get("tool_calls"), None), "calls"),
            (_number_or(measured.get("output_tokens"), None), "output tokens")) if text is not None]
        return f"""<article class="ask" {attrs}>
<h4 class="ask-title"><span class="mono">{esc(aid)}</span>{title}</h4>{tags}
<p class="requested">{esc(ask.get("requested_behavior"))}</p>
<p class="compact-cost">{" · ".join(costs) or "No measurements recorded"}</p>
<div class="links">{refs}</div></article>"""
    facts = [("Time across the linked events", _duration_or(measured.get("span_seconds"))),
             ("Tool calls / failed", _pair_or(measured.get("tool_calls"), measured.get("failed_tool_calls")))]
    if measured.get("output_tokens") is not None:
        facts.append(("Output tokens", number(measured.get("output_tokens"))))
    costs = '<dl class="ask-cost">' + "".join(f"<div><dt>{esc(k)}</dt><dd>{esc(v)}</dd></div>" for k, v in facts) + "</dl>"
    saving = ask.get("modeled_saving")
    model = (f"{saving.get('claim')}\nComparator: {saving.get('comparator')}\n"
             f"Assumption: {saving.get('assumption')}\nUncertainty: {saving.get('uncertainty')}") if saving else "Not estimated."
    detail = [
        ("Observation", ask.get("how_observed")), ("Consequence", ask.get("consequence")),
        ("Verify the change", ask.get("verification")), ("Workaround", ask.get("workaround") or "None recorded."),
        ("Measurement basis", measured.get("basis") or "No measurement basis recorded."),
        ("Estimated saving", model),
    ]
    details = '<dl class="detail-grid">' + "".join(f"<div><dt>{esc(k)}</dt><dd>{esc(v)}</dd></div>" for k, v in detail) + "</dl>"
    shared = event_links(measured.get("shared_events"))
    if shared:
        details += f'<p class="notice warn">Costs overlap with another ask at {shared}. Do not add them as independent savings.</p>'
    if ask.get("invalid_refs"):
        details += f'<p class="notice warn">Unsupported references removed: {esc(", ".join(ask["invalid_refs"]))}.</p>'
    return f"""<article class="ask" id="{esc(aid)}" {attrs}><div class="ask-main">
<div class="ask-rank">{index + 1:02d}<small>{esc(aid)}</small></div><div><h3 class="ask-title">{title}</h3>{tags}
<p class="requested">{esc(ask.get("requested_behavior"))}</p>
<p class="rationale">{esc(ask.get("priority_rationale"))}</p><div class="links">{refs or "No valid event reference"}<a href="#{fragment}-detail">Inspect evidence and verification</a></div></div>{costs}</div>
<details class="ask-details" id="{fragment}-detail"><summary>Observation, verification, and measurement basis</summary>{details}</details></article>"""


def toolbar(noun, kinds=(), sorts=(), compare=False):
    kinds_html = ('<label>Show<select data-kind><option value="">All</option>' + "".join(
        f'<option value="{esc(value)}">{esc(label)}</option>' for value, label in kinds) + "</select></label>") if kinds else ""
    sorts_html = ('<label>Order<select data-sort><option value="order">Original order</option>' + "".join(
        f'<option value="{esc(value)}">{esc(label)}</option>' for value, label in sorts) + "</select></label>") if sorts else ""
    compare_html = '<button class="primary" type="button" data-compare>Compare selected</button>' if compare else ""
    return (f'<div class="toolbar js-only"><label>Find {esc(noun)}<input type="search" data-query placeholder="Search this report"></label>'
            f'{kinds_html}{sorts_html}{compare_html}<button type="button" data-reset>Reset</button>'
            '<span class="filter-count" data-count aria-live="polite"></span></div>')


def asks_section(run, data):
    asks = data.get("asks") or []
    controls = toolbar("asks", [(k, v[0]) for k, v in STATUSES.items() if k in (
        "verified_defect", "observed_friction", "untested_risk", "feature_request")],
        [("span", "Longest linked span"), ("tokens", "Most output tokens"),
         ("calls", "Most tool calls"), ("failed", "Most failed calls")])
    count = f'{len(asks)} requested change{"s" if len(asks) != 1 else ""}'
    if not asks and data.get("extraction_status") != "ok":
        count = "Not known"
    return ('<section class="section" id="asks" data-filter-scope="asks"><div class="section-heading">'
            f'<h2>Product asks</h2><p>{count}</p></div>'
            '<p class="section-intro">Ordered by the reporter’s priority rationale. Costs belong to the linked events; '
            'overlapping costs are not additive.</p>' + (controls if asks else "")
            + '<div class="asks" data-items>' + "".join(ask_card(a, i) for i, a in enumerate(asks)) + "</div>"
            + ('<p class="empty" data-empty hidden>No asks match. Reset the filters to see the complete register.</p>' if asks else empty_register(data))
            + "</section>")


def annotations(markdown, data, events):
    """Attach only cited labels. Narrative steps take precedence over broader ask labels."""
    valid = {event["eid"] for event in events}
    result = {eid: {"labels": [], "sources": [], "asks": []} for eid in valid}

    def add(refs, names, source):
        for eid in refs:
            if eid in result:
                result[eid]["labels"] = list(dict.fromkeys(result[eid]["labels"] + names))
                if source not in result[eid]["sources"]:
                    result[eid]["sources"].append(source)

    in_chronology, blocks, block = False, [], []
    for line in markdown.splitlines():
        if line.startswith("## "):
            if block:
                blocks.append("\n".join(block)); block = []
            in_chronology = "chronolog" in line.lower()
        elif in_chronology:
            if re.match(r"^\s*\d+[.)]\s+", line) and block:
                blocks.append("\n".join(block)); block = []
            if block or re.match(r"^\s*\d+[.)]\s+", line):
                block.append(line)
    if block:
        blocks.append("\n".join(block))
    for block in blocks:
        first = re.sub(r"^\s*\d+[.)]\s+", "", block).lstrip("* ")
        names = [name for name, (icon, _) in LABELS.items()
                 if re.match(rf"(?:{re.escape(icon)}\s*)?(?:\*\*)?{re.escape(name)}\b", first)]
        add(re.findall(r"\bE-\d{3,}\b", block), names, "Chronological account")
    narrated = {eid for eid, info in result.items() if info["labels"]}
    for ask in data.get("asks") or []:
        refs = [ref for ref in ask.get("event_refs") or [] if ref in valid]
        for eid in refs:
            result[eid]["asks"].append(ask.get("id", "Ask"))
        add([eid for eid in refs if eid not in narrated],
            [name for name in ask.get("labels") or [] if name in LABELS], f"Ask {ask.get('id', '')}")
    for strength in data.get("strengths") or []:
        add(strength.get("event_refs") or [], ["Delight"], "What helped")
    for gate in data.get("gates") or []:
        add(gate.get("event_refs") or [], ["Gate"], "Times a person was needed")
    return result


def elapsed(run, event):
    try:
        value = seconds_between(run.get("task_started_at"), event.get("at"))
        return "+" + duration(value) if value is not None else "Time unavailable"
    except (ValueError, TypeError):
        return "Time unavailable"


def journey_map(run, events, marks):
    groups = []
    for i, event in enumerate(events):
        kinds = marks[event["eid"]]["labels"]
        if i not in (0, len(events) - 1) and not kinds and not event.get("is_error"):
            continue
        primary = kinds[0] if kinds else None
        if groups and primary and primary == groups[-1]["label"] and i == groups[-1]["end"] + 1:
            groups[-1]["refs"].append(event["eid"])
            groups[-1]["end"] = i
        else:
            groups.append({"event": event, "label": primary, "refs": [event["eid"]], "end": i})
    shown = groups[:24]
    if not shown:
        return '<div class="empty">No event map is available. Read the narrative and its evidence limits below.</div>'
    # Each step is a box that wraps: the whole text shows, at any width, with no sideways scroll.
    parts = ['<div class="journey-map"><ol class="journey-steps">']
    for group in shown:
        event = group["event"]
        eid = event["eid"]
        kinds = marks[eid]["labels"]
        label = kinds[0] if kinds else ("Failed call" if event.get("is_error") else "Event")
        icon, tone = LABELS.get(label, ("●", "bad" if event.get("is_error") else ""))
        action = re.sub(r"\s+", " ", str(event.get("input") or event.get("text") or event.get("name") or "Recorded event"))
        references = eid if len(group["refs"]) == 1 else eid + "–" + group["refs"][-1]
        parts.append(f'<li class="step {tone}"><a href="#{eid}" aria-label="{esc(references)}: {esc(label)}">'
                     f'<span class="step-label">{icon} {esc(label)}</span>'
                     f'<span class="step-meta">{esc(references)} · {esc(elapsed(run, event))}</span>'
                     f'<span class="step-title">{esc(action)}</span></a></li>')
    parts.append("</ol></div>")
    count = sum(len(group["refs"]) for group in shown)
    parts.append(f'<p class="small muted">{len(shown)} steps summarize {count} of {len(events)} recorded events'
                 + ("; map limited to the first 24 steps" if len(groups) > 24 else "")
                 + ". Consecutive events with the same annotation share a step. Steps are in recorded order; "
                 "the order does not prove a cause. Each step links to the event table.</p>")
    return "".join(parts)


def happenings(run, events, marks):
    rows = []
    for i, event in enumerate(events):
        eid, info = event["eid"], marks[event["eid"]]
        kinds = info["labels"]
        group = kinds + (["Obstacles"] if any(k != "Delight" for k in kinds) or event.get("is_error") else [])
        tags = labels(kinds) or badge("Agent note" if event.get("kind") == "text" else "Tool call")
        action = event.get("input") or event.get("text") or event.get("name") or "No event detail"
        output = event.get("output")
        outcome = ("Failed" if event.get("is_error") else "Completed") if event.get("is_error") is not None else "Outcome not recorded"
        details = (f'<details><summary>{esc(outcome)} · inspect response</summary><pre>{esc(output)}</pre></details>'
                   if output else f'<small>{esc(outcome if event.get("kind") == "tool" else "Recorded agent text")}</small>')
        links = "".join(f'<a class="mono" href="report.html#{quote(str(aid), safe="")}">{esc(aid)}</a>' for aid in dict.fromkeys(info["asks"])) or '<span class="muted">—</span>'
        rows.append(f'<tr id="{eid}" data-item data-order="{i}" data-kinds="{esc("|".join(group))}">'
                    f'<td class="event-identity"><a class="mono" href="#{eid}">{eid}</a><small>{esc(elapsed(run, event))}</small>'
                    f'<small>{esc(event.get("name") or event.get("kind"))}</small></td>'
                    f'<td class="event-kind">{tags}<small>{esc("; ".join(info["sources"]))}</small></td>'
                    f'<td class="event-action"><code>{esc(action)}</code>{details}</td><td class="event-asks">{links}</td></tr>')
    controls = toolbar("events", [("Obstacles", "Obstacles"), *[(key, key) for key in LABELS]])
    return ('<section class="section" id="happenings" data-filter-scope="events"><div class="section-heading">'
            '<h2>Every event, in order</h2><p>Every recorded event, with evidence links</p></div>' + controls
            + '<div class="table-wrap"><table class="happenings"><thead><tr><th scope="col">Event / elapsed</th>'
            '<th scope="col">Annotation</th><th scope="col">Action and response</th><th scope="col">Linked asks</th>'
            '</tr></thead><tbody data-items>' + "".join(rows) + "</tbody></table></div>"
            '<p class="empty" data-empty hidden>No matching events. Reset the filters to restore the full timeline.</p></section>')


def journey_body(run, data, tel, summary, markdown):
    events = [event for event in tel.get("events") or [] if isinstance(event.get("eid"), str) and EVENT_ID.fullmatch(event["eid"])]
    marks = annotations(markdown, data, events)
    shown = both_ends(markdown, JOURNEY_PAGE_MAX, 4000)
    cut = "" if shown == markdown else ('<p class="notice">This account is very long. Its beginning and its end are below. The whole account is in '
                                        '<a href="journey.md">journey.md</a>.</p>')
    legend = "".join(f'<span>{icon} {esc(name)}</span>' for name, (icon, _) in LABELS.items())
    # Link citations only when the referenced event is available in the current evidence.
    cited = re.sub(r"\[(E-\d{3,})\](?!\()", lambda m: f"[{m[1]}](#{m[1]})" if m[1] in marks else m[0], shown)
    return (review_notice(run, data) + summary_strip(run, summary) + configuration_overview(run)
            + '<section class="section"><div class="section-heading"><h2>Journey map</h2>'
            '<a href="#account">Read the first-person account</a></div>' + journey_map(run, events, marks)
            + f'<details><summary>AJX annotation legend</summary><div class="legend">{legend}</div>'
            '<p class="small muted">A label describes an observation. It does not assign a severity or prove a cause.</p></details></section>'
            + '<section class="section" id="account"><h2>First-person account</h2>'
            f'<p class="section-intro">{esc(run.get("journey_provenance") or "Provenance unavailable")}</p>' + cut
            + '<article class="panel narrative">' + mdlite.render(cited or "No journey was recorded.") + "</article></section>"
            + (happenings(run, events, marks) if events else '<div class="notice warn">No normalized event evidence is available. '
               'A narrative alone cannot supply measured event timing or costs.</div>')
            + configuration_section(run))


def declared_outcome(run):
    """What the agent said last, line by line, and what of it is not on this page."""
    text, cut = run.get("task_outcome_declared"), run.get("final_message") or {}
    if not text:
        return "<p>Not recorded</p>"
    notes = []
    if cut.get("file"):
        notes.append(f'This text has {esc(number(cut.get("characters")))} characters. Its beginning and its end are below. The whole text is in '
                     f'<a href="{esc(cut["file"])}">{esc(cut["file"])}</a>.')
    if cut.get("earlier_lines"):
        notes.append(f'The agent printed {esc(number(cut["earlier_lines"]))} lines before this text. They are in '
                     '<a href="execute.raw.jsonl">execute.raw.jsonl</a>.')
    return (f'<p class="notice">{" ".join(notes)}</p>' if notes else "") + f'<div class="declared">{esc(text)}</div>'


def run_body(run, data, summary, digest, journey_exists):
    evidence = run.get("evidence") or {}
    coverage = [("Usage", evidence.get("usage_coverage")), ("Tool calls", evidence.get("tool_call_coverage")),
                ("Timestamps", evidence.get("timestamp_coverage")), ("Narrative", run.get("journey_provenance")),
                ("Prompt SHA-256", (run.get("task_prompt") or {}).get("sha256")),
                ("Trial SHA-256", run.get("evaluation_wrapper_sha256")), ("Skill revision", run.get("ajx_skill_revision"))]
    coverage_html = '<dl class="coverage">' + "".join(f"<dt>{esc(k)}</dt><dd>{esc(v or 'Unavailable')}</dd>" for k, v in coverage) + "</dl>"
    agent = run.get("agent") or {}
    doubts = "".join(f'<div class="notice warn">In doubt: check {esc(note)}</div>' for note in envcheck.doubt_notes(run))
    checks = ('<h3>Task outcome</h3>' + verdict(run.get("task_outcome_verified"), run.get("checks_with_auth_errors"))
              + in_doubt(envcheck.in_doubt(run)) + doubts + f'<p>{esc(run.get("verification_scope"))}</p>'
              + f'<p class="small muted">Stop reason: {esc(run.get("task_stop_reason") or "Unknown")}</p>'
              + '<a href="verify.json">Inspect verification checks</a>')
    strengths = "".join(f'<li><strong>{esc(s.get("title"))}</strong><p>{esc(s.get("how_observed"))} '
                        f'{event_links(s.get("event_refs"))}</p></li>' for s in data.get("strengths") or [])
    gates = "".join(f'<li><strong>{esc(g.get("trigger"))}</strong> {badge("Resolved" if g.get("resolved") else "Unresolved", "good" if g.get("resolved") else "warn")}'
                    f'<p>{esc(g.get("agent_action"))} {event_links(g.get("event_refs"))}</p></li>' for g in data.get("gates") or [])
    journey_link = ('<a href="pretty-journey.html">Open journey map and event table</a>' if journey_exists else
                    '<span class="muted">Journey unavailable; inspect the evidence digest below.</span>')
    return (review_notice(run, data) + summary_strip(run, summary) + configuration_overview(run) + asks_section(run, data)
            + configuration_section(run)
            + '<section class="section"><div class="section-heading"><h2>Trace the experience</h2>' + journey_link + "</div>"
            + '<div class="two-columns"><div class="panel"><h3>What helped</h3>'
            + (f"<ul>{strengths}</ul>" if strengths else '<p class="muted">No specific strength recorded.</p>')
            + '</div><div class="panel"><h3>Times a person was needed</h3>'
            + (f"<ul>{gates}</ul>" if gates else '<p class="muted">No point where a person was needed was recorded.</p>') + "</div></div></section>"
            + '<section class="section" id="verification"><h2>Verification and coverage</h2><div class="two-columns">'
            + f'<div class="panel">{checks}</div>'
            + f'<div class="panel wide"><h3>Agent’s declaration at stop</h3>{declared_outcome(run)}</div>'
            + f'<div class="panel"><h3>Evidence coverage</h3>{coverage_html}</div></div></section>'
            + '<section class="section" id="method"><h2>Method and limits</h2><div class="panel">'
            + f'<p class="small">{esc(agent.get("harness_name"))} {esc(agent.get("harness_version"))}; '
            f'model {esc(agent.get("model_id") or agent.get("model_requested") or "default")}; '
            f'configuration {esc((agent.get("settings") or {}).get("config") or "unknown")}.</p>'
            + '<ul>' + "".join(f"<li>{esc(note)}</li>" for note in run.get("limitations") or ["No additional limitation recorded."]) + "</ul>"
            + '<p class="small">Shared events can contribute to several asks. Their costs cannot be added as independent savings. '
            'An estimated saving needs something measured to compare with, and a measurement after the change.</p></div>'
            + '<details class="panel"><summary>Full evidence digest</summary>' + mdlite.render(digest or "No digest available.") + "</details></section>")


def overview_title(product, runs):
    """The index.html title: a compare page needs more than one run."""
    return f"{product}: run overview" if runs == 1 else f"{product}: compare runs"


def overview_subtitle(trial_id, runs, configurations):
    """The line under the index.html title."""
    return f"{trial_id} / 1 run" if runs == 1 else f"{trial_id} / {runs} runs / {configurations} configurations"


def _consistency_label(key):
    """The name the page shows for a consistency key of matrix.json."""
    return "run times can be compared" if key == "wall_clock_comparable" else key.replace("_", " ")


def timed(rows):
    """The number of runs with a time: one alone has nothing to be compared with."""
    return sum(row.get("elapsed_seconds") is not None for row in rows)


def at_once(rows):
    """How many attempts ran at the same time while each timed run did its task, and whether the run times can be
    compared: True when each ran alone, False when some ran beside others, None when that is not known."""
    runs = {}
    for row in rows:
        n = row.get("attempts_at_once")
        n = n if type(n) is int and n > 0 else 0
        if n or row.get("elapsed_seconds") is not None:  # else its task did not run, or left no time to compare
            runs.setdefault(n, []).append(str(row["run_id"]))
    if not runs:
        return "no run has a time", None
    parts = []
    for n in sorted(runs, reverse=True):
        ids = runs[n] if len(runs[n]) <= 6 else [*runs[n][:5], f"and {len(runs[n]) - 5} more"]
        parts.append(str(n or "not recorded") + (f" ({', '.join(ids)})" if len(runs) > 1 else ""))
    return "; ".join(parts), False if max(runs) > 1 else None if 0 in runs else True


def matrix_body(spec, rows, cells, consistency, registers, markdown, clusters=None):
    product = spec["trial"]["product"]
    # One run has nothing to compare it with: the page then speaks of that run.
    single = len(rows) == 1
    if single:
        out = ['<section class="section" data-filter-scope="runs"><div class="section-heading">'
               '<h2>What this run asked for</h2><p>1 run</p></div>'
               '<p class="section-intro">The changes this run asked the product for, with its evidence status and measured costs. '
               'Record another run of this trial to compare runs side by side.</p>']
    else:
        out = ['<section class="section" data-filter-scope="runs"><div class="section-heading">'
               '<h2>What each run asked for</h2>'
               f'<p>{len(rows)} runs across {len(cells)} configurations</p></div>'
               '<p class="section-intro">Read the requested changes side by side. Each column retains its product version, '
               'agent, evidence status, and measured costs.</p>']
    if consistency.get("changed_since_these_runs"):
        out.append(changed_notice(consistency["changed_since_these_runs"]))
    if consistency["wall_clock_comparable"] is False:
        out.append('<div class="notice warn"><strong>Concurrent runs.</strong> Run times are shown for context and cannot be compared. '
                   f'How many ran at the same time: {esc(consistency.get("attempts_at_once"))}.</div>')
    elif consistency["wall_clock_comparable"] is None and timed(rows) > 1:
        out.append('<div class="notice warn"><strong>Run times may not be comparable.</strong> '
                   f'How many ran at the same time: {esc(consistency.get("attempts_at_once"))}.</div>')
    if consistency.get("shared_home"):
        out.append(f'<div class="notice"><strong>Same home folder.</strong> {esc(consistency["shared_home"])}</div>')
    if len(consistency["product_versions"]) > 1:
        out.append('<div class="notice">Multiple product versions are present. Compare equivalent tasks and starting conditions; '
                   'a version change and an agent change are separate factors.</div>')
    if not single:
        out.append(toolbar("runs", [(h, h) for h in sorted({str(r["harness"]) for r in rows})],
                           [("asks", "Most asks"), ("elapsed", "Longest task time"), ("failed", "Most failed calls")], compare=True))
    out.append('<div class="compare-grid" data-items>')
    for i, row in enumerate(rows):
        data = registers[row["dir"]]
        prefix = "runs/" + quote(row["dir"], safe="") + "/"
        model = row.get("model_id") or row.get("model_requested") or "Default model"
        asks = data.get("asks") or []
        profiles = configuration_values(row)
        # Known profile facts keep a line each; unknown ones share one quiet line.
        known, unknown = _split_unknown(profiles[:4])
        header = [f"{esc(label)}: {esc(value)}" for label, value in known]
        version = row.get("product_version")
        unknown = [esc(label) for label in ([] if version else ["Product version"]) + unknown]
        if unknown:
            header.append(f'<span class="run-unknown">{NOT_RECORDED}: {", ".join(unknown)}</span>')
        tokens = row.get("output_tokens")
        missing_usage = _usage_note(row.get("usage_status"))
        missing_usage = f' <span class="small muted">({esc(missing_usage)})</span>' if missing_usage else ""
        profile_header = "<br>".join(header)
        pick = (f'<p class="run-id">{esc(row["run_id"])}</p>' if single else
                f'<label class="select-run js-only"><input type="checkbox" data-select-run checked>{esc(row["run_id"])}</label>')
        out.append(f'<article class="run-card" data-item data-order="{i}" data-kinds="{esc(row["harness"])}" '
                   f'data-asks="{len(asks)}" data-elapsed="{esc(row.get("elapsed_seconds"))}" data-failed="{esc(row.get("failed_tool_calls"))}">'
                   f'<header><p class="run-verdict">{verdict(row.get("verified"), row.get("verify_auth_errors"))}{in_doubt(len(row.get("check_notes") or []))}</p>{pick}'
                   f'<h3>{esc(product)}{" " + esc(version) if version else ""}</h3>'
                   f'<div class="run-config"><strong>{esc(row["harness"])}</strong><br>{esc(model)}<br>'
                   f'{esc(row.get("config"))} configuration · {esc(row["run_id"])}<br>{profile_header}</div>'
                   '<dl class="run-facts"><div><dt>Task time</dt>'
                   f'<dd>{esc(_duration_or(row.get("elapsed_seconds")))}</dd></div><div><dt>Output tokens</dt>'
                   + (f'<dd>{NOT_RECORDED}{missing_usage}</dd></div>' if tokens is None else
                      f'<dd>{esc(number(tokens))} <span class="small muted">({esc(row.get("usage_status") or "unavailable")})</span></dd></div>')
                   + f'<div><dt>Tool calls / failed</dt><dd>{esc(_pair_or(row.get("tool_calls"), row.get("failed_tool_calls")))}</dd></div>'
                   f'<div><dt>Times a person was needed</dt><dd>{NOT_RECORDED if row["gates"] is None else row["gates"]}</dd></div></dl></header><div class="run-asks">')
        if row.get("review_status") == "incomplete":
            out.append('<div class="notice bad">Review incomplete. Do not interpret an empty register as a clean run.</div>')
        if row.get("teardown") in ("failed", "auth_errors", "skipped", "unfinished"):
            out.append(f'<div class="notice bad">Cleanup not confirmed. <a href="{prefix}teardown.json">Inspect cleanup</a>.</div>')
        elif row.get("cleanup_not_confirmed"):   # it never ended, so it has no record
            out.append(f'<div class="notice bad">Cleanup not confirmed: {esc(row["cleanup_not_confirmed"])}. Resources may still exist; '
                       '<code>ajx status</code> says what is left now.</div>')
        else:
            out.append(_hand_notice({"not_run": row.get("teardown_not_run")}))
        out.append(environment_cleanup_notice(row, prefix))
        if row.get("check_side"):
            out.append(f'<p class="small muted">Verdict: {esc(row["check_side"])}.</p>')
        if row.get("worker_problem") and row.get("verified") != "worker_failed":
            out.append(f'<div class="notice warn">Before the checks failed, {esc(row["worker_problem"])}: they judged only '
                       'what it left behind.</div>')
        elif row.get("worker_problem"):
            out.append(f'<div class="notice warn">Not verified: {esc(row["worker_problem"])}; the checks passed, but they do '
                       'not show that the worker did the task.</div>')
        if row.get("verify_auth_errors"):
            out.append('<div class="notice warn">Verification encountered credential errors. Inspect the checks before comparing outcomes.</div>')
        out += [f'<div class="notice warn">In doubt: check {esc(note)}</div>' for note in row.get("check_notes") or []]
        if row.get("verify_without_program"):
            out.append(f'<div class="notice warn">{row["verify_without_program"]} check(s) did not find a program they need, so the verdict '
                       'may say nothing about the work. Inspect the checks before comparing outcomes.</div>')
        out.append("".join(ask_card(ask, n, prefix=prefix, compact=True) for n, ask in enumerate(asks)) if asks else empty_register(data))
        out.append('<details><summary>Configuration coverage and limits</summary><p class="small">'
                   + esc("; ".join(f"{label}: {value}" for label, value in profiles[4:]))
                   + f'</p><p class="small">{esc(profile_coverage(row))}</p>'
                   '<p class="small">Enabled extensions do not prove use. Missing loaded/invoked telemetry remains unknown. '
                   'A private HOME is not a filesystem sandbox.</p>'
                   + '<ul>' + "".join(f'<li>{esc(note)}</li>' for note in profile_limitations(row)) + "</ul>"
                   + f'<div class="links">{profile_links(row, prefix)}<a href="{prefix}run.json">Complete run evidence</a></div></details>')
        out.append(f'</div><footer class="links"><a href="{prefix}report.html">Full ask register</a>'
                   f'<a href="{prefix}pretty-journey.html">Journey</a></footer></article>')
    out.append('</div><p class="empty" data-empty hidden>No runs match the current selection. Reset to see the complete matrix.</p></section>')
    measurements = "Run measurements" if single else "Technical comparison"
    out.append(f'<section class="section" id="measurements"><h2>{measurements}</h2>'
               '<p class="section-intro">Complete run measurements. A dash (—) means the value was not recorded. '
               'Output tokens use each model’s tokenizer; provider dollars and credits keep separate units.</p>'
               '<p class="scroll-hint" data-scroll-hint>Scroll the table sideways to see all 12 columns.</p>'
               f'<div class="table-wrap" tabindex="0" role="region" aria-label="{measurements} table"><table><thead><tr>')
    headings = ["Run / product version", "Harness / model", "Environment / backend", "Agent profile / extensions",
                "Environment cleanup", "Verified", "Task time", "Calls / failed", "Output tokens", "Asks", "Provider USD", "Credits"]
    out.append("".join(f'<th scope="col">{h}</th>' for h in headings) + "</tr></thead><tbody>")
    for row in rows:
        prefix = "runs/" + quote(row["dir"], safe="") + "/"
        profiles = [value for _, value in configuration_values(row)]
        dash = {value: "—" if value == "unknown" else esc(value) for value in (profiles[0], profiles[2])}
        measure = {key: "—" if row.get(key) is None else esc(number(row.get(key)))
                   for key in ("output_tokens", "cost_estimate_usd", "credits")}
        extensions = "".join(f"<small>{kind} (declared): {esc(value)}</small>" for kind, value in
                             zip(("Skills", "Plugins", "Hooks"), profiles[3:6]) if value != "unknown")
        usage = row.get("usage_status") if row.get("output_tokens") is not None else _usage_note(row.get("usage_status"))
        values = [f'<a class="mono" href="{prefix}report.html">{esc(row["run_id"])}</a><small>{esc(row.get("product_version") or "—")}</small>',
                  f'{esc(row["harness"])}<small>{esc(row.get("model_id") or row.get("model_requested") or "default")}</small>',
                  f'{dash[profiles[0]]}' + (f'<small>{esc(profiles[1])}</small>' if profiles[1] != "unknown" else "") +
                  f'<small><a href="{prefix}report.html#configuration">Capabilities and limits</a></small>',
                  dash[profiles[2]] + extensions,
                  badge(profiles[6], "bad" if cleanup_problem(row.get("environment_cleanup")) else ""),
                  verdict(row.get("verified"), row.get("verify_auth_errors")) + in_doubt(len(row.get("check_notes") or []))
                  + ("<small>a check did not find its program</small>" if row.get("verify_without_program") else ""), esc(_duration_or(row.get("elapsed_seconds"), "—")),
                  f'{esc(_pair_or(row.get("tool_calls"), row.get("failed_tool_calls"), "—"))}<small>{esc(row.get("tool_status"))}</small>',
                  f'{measure["output_tokens"]}<small>{esc(usage)}</small>',
                  "—<small>no register</small>" if row["asks"] is None else str(row["asks"]), measure["cost_estimate_usd"], measure["credits"]]
        out.append("<tr>" + "".join(f"<td>{value}</td>" for value in values) + "</tr>")
    out.append("</tbody></table></div></section>")
    if clusters:
        out.append('<section class="section"><h2>Related asks across runs</h2>'
                   '<p class="section-intro">Reporter-inferred groups. Inspect each member before treating them as the same defect.</p>')
        unread = ", ".join(str(row["run_id"]) for row in rows if row["asks"] is None)
        if unread:
            out.append('<div class="notice warn">Not in these groups, because there is no register of what they asked for: '
                       f'{esc(unread)}.</div>')
        for cluster in clusters:
            links = " ".join(f'<a href="runs/{quote(str(m["run_id"]), safe="")}/report.html#{quote(str(m["ask_id"]), safe="")}">'
                             f'{esc(m["run_id"])}/{esc(m["ask_id"])}</a>' for m in cluster["members"])
            out.append(f'<div class="panel"><h3>{esc(cluster["title"])}</h3><div class="links">{links}</div></div>')
        out.append("</section>")
    shared = "What this run was made with" if single else "Can these runs be compared?"
    out.append(f'<section class="section"><h2>{shared}</h2><div class="panel"><dl class="coverage">')
    for key, value in consistency.items():
        out.append(f'<dt>{esc(_consistency_label(key))}</dt><dd>{esc(plain(value))}</dd>')
    out.append('</dl></div><details class="panel"><summary>Complete matrix, variance, and source records</summary>'
               + mdlite.render(markdown) + "</details></section>")
    if not rows:
        out.insert(0, '<div class="empty">No runs have been recorded yet. Run the trial to populate this comparison.</div>')
    return "".join(out)
