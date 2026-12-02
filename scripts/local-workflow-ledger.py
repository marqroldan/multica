#!/usr/bin/env python3
"""Apply one trusted local owner event to an existing project workflow ledger."""

import argparse
from datetime import datetime, timezone
import errno
import fcntl
import json
import os
from pathlib import Path
import re
import stat
import sys
import tempfile
import uuid


EVENT_LIMIT = 256 * 1024
LEDGER_LIMIT = 1 << 20
SETTLED = {"completed", "failed", "cancelled", "detached"}
GOAL_STATUSES = {"queued", "working", "verifying", "rework", "blocked", "paused", "accepted"}
COMMON = "action expected_revision goal_id actor"
EVENT_FIELDS = {
    "intake": ("title source_ref criteria next_action", "reviewer"),
    "bind-issue": ("issue_id issue_terminal", ""),
    "rebind-issue": ("previous_issue_id issue_id issue_terminal evidence_ref", ""),
    "name-reviewer": ("reviewer", ""),
    "plan": ("next_action", ""),
    "admit": ("attempt_id harness attempt_owner session_ref return_ref admission_ref next_action", ""),
    "terminal": ("attempt_id status session_ref return_ref receipt_ref next_action", "result_ref"),
    "evidence": ("criterion_id evidence_ref", ""),
    "submit-review": ("artifact_revision next_action", ""),
    "rework": ("artifact_revision evidence_ref criterion_ids next_action", ""),
    "request-rework": ("reviewer artifact_revision evidence_ref criterion_ids next_action", ""),
    "accept": ("artifact_revision evidence_ref next_action", ""),
    "pause": ("next_action", ""),
    "resume": ("status next_action", ""),
}
FENCE = chr(96) * 3
BLOCK_START = re.compile(r"^" + FENCE + r"local-workflow\r?$", re.MULTILINE)
BLOCK_END = re.compile(r"^" + FENCE + r"\r?$", re.MULTILINE)
RFC3339 = re.compile(
    r"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)"
)


class LedgerError(Exception):
    """An actionable error whose text contains only fixed diagnostic messages."""


def require(condition, message):
    if not condition:
        raise LedgerError(message)


def fields(value, required, optional=""):
    require(type(value) is dict, "Expected a JSON object.")
    keys = set(value)
    required_keys = set(required.split())
    require(required_keys <= keys <= required_keys | set(optional.split()),
            "JSON object has missing or unexpected fields.")


def label(value):
    require(isinstance(value, str) and 0 < len(value) <= 2048 and value.strip() == value
            and not any(ord(char) < 32 or 127 <= ord(char) <= 159
                        or 0xD800 <= ord(char) <= 0xDFFF or char in "\ufeff\ufffd"
                        for char in value),
            "Expected non-empty single-line text up to 2,048 characters without invalid characters.")
    return value


def validate_labels(value, except_keys=()):
    for key, item in value.items():
        if key not in except_keys:
            label(item)


def record_id(value):
    label(value)
    require(not any(char.isspace() for char in value), "Record IDs cannot contain whitespace.")
    return value


def issue_id(value):
    try:
        parsed = uuid.UUID(value)
    except (AttributeError, ValueError) as error:
        raise LedgerError("Issue ID must be a canonical nonzero UUID.") from error
    require(str(parsed) == value and parsed.int != 0, "Issue ID must be a canonical nonzero UUID.")


def criterion_ids(values):
    require(type(values) is list and bool(values), "Provide the affected criterion IDs.")
    ids = {record_id(item) for item in values}
    require(len(ids) == len(values), "Duplicate affected criterion ID.")
    return ids


def decode(raw):
    def object_from_pairs(entries):
        result = {}
        for key, value in entries:
            require(key not in result, "Duplicate JSON object key.")
            result[key] = value
        return result

    def invalid_constant(_):
        raise LedgerError("Only strict JSON values are accepted.")

    try:
        return json.loads(
            raw, object_pairs_hook=object_from_pairs, parse_constant=invalid_constant
        )
    except (ValueError, RecursionError) as error:
        raise LedgerError("Invalid UTF-8 JSON.") from error


def records(values):
    require(type(values) is list, "Expected a JSON array of records.")
    ids = set()
    for value in values:
        require(type(value) is dict and "id" in value, "Record ID is required.")
        key = record_id(value["id"])
        require(key not in ids, "Duplicate record ID.")
        ids.add(key)
        yield value


def validate_ledger(ledger):
    fields(ledger, "source_revision observed_at goals")
    validate_labels(ledger, ("goals",))
    stamp = ledger["observed_at"]
    require(RFC3339.fullmatch(stamp), "Invalid ledger observation timestamp.")
    try:
        datetime.fromisoformat(stamp[:19])
    except ValueError as error:
        raise LedgerError("Invalid ledger observation timestamp.") from error

    issues = set()
    sources = set()
    receipts = set()
    for goal in records(ledger["goals"]):
        fields(goal, "id title status owner next_action source_ref criteria attempts",
               "issue_id issue_binding_ref reviewer artifact_revision acceptance rework_history")
        validate_labels(goal, ("criteria", "attempts", "acceptance", "rework_history"))
        require(goal["status"] in GOAL_STATUSES, "Unknown goal status.")
        require(goal.get("reviewer") != goal["owner"], "Review must be independent of the goal owner.")
        require(goal["source_ref"] not in sources, "Source request already has a goal.")
        sources.add(goal["source_ref"])
        if "issue_id" in goal:
            issue = goal["issue_id"]
            issue_id(issue)
            require(issue not in issues, "An issue is already bound to another goal.")
            issues.add(issue)
        require("issue_binding_ref" not in goal or "issue_id" in goal,
                "Issue binding evidence requires a bound issue.")
        require(type(goal["criteria"]) is list and bool(goal["criteria"]), "A goal needs criteria.")
        for criterion in records(goal["criteria"]):
            fields(criterion, "id label status", "evidence_ref")
            validate_labels(criterion)
            status = criterion["status"]
            require(status in {"pending", "evidenced", "accepted"}, "Unknown criterion status.")
            require((status == "pending") == ("evidence_ref" not in criterion),
                    "Criterion status and evidence reference disagree.")
            require((status == "accepted") == (goal["status"] == "accepted"),
                    "Criterion acceptance and goal acceptance disagree.")
        for attempt in records(goal["attempts"]):
            fields(attempt, "id harness owner status session_ref return_ref admission_ref",
                   "result_ref receipt_ref")
            validate_labels(attempt)
            status = attempt["status"]
            require(status == "running" or status in SETTLED, "Unknown attempt status.")
            require(("receipt_ref" in attempt) == (status in SETTLED),
                    "A terminal receipt is required for a settled attempt and forbidden while running.")
            for key in ("admission_ref", "receipt_ref"):
                receipt = attempt.get(key)
                if receipt:
                    require(receipt not in receipts, "Attempt receipt was already recorded.")
                    receipts.add(receipt)
        validate_rework_history(goal)
        require(("acceptance" in goal) == (goal["status"] == "accepted"),
                "Goal status and acceptance record disagree.")
        if "acceptance" in goal:
            acceptance = goal["acceptance"]
            fields(acceptance, "owner revision evidence_ref")
            validate_labels(acceptance)
            require(acceptance["owner"] == goal.get("reviewer") and independent(goal, acceptance["owner"])
                    and acceptance["revision"] == goal.get("artifact_revision")
                    and all(attempt["status"] in SETTLED for attempt in goal["attempts"]),
                    "Recorded acceptance lacks the named reviewer, revision or settled attempts.")


def independent(goal, actor):
    return actor != goal["owner"] and all(attempt["owner"] != actor for attempt in goal["attempts"])


def validate_rework_history(goal):
    history = goal.get("rework_history", [])
    require(type(history) is list, "Rework history must be an array.")
    known = {criterion["id"] for criterion in goal["criteria"]}
    receipts = set()
    for review in history:
        fields(review, "owner revision evidence_ref criterion_ids")
        validate_labels(review, ("criterion_ids",))
        require(independent(goal, review["owner"]), "Recorded rework lacks an independent reviewer.")
        require(criterion_ids(review["criterion_ids"]) <= known, "An affected criterion does not exist.")
        receipt = review["evidence_ref"]
        require(receipt not in receipts, "Rework evidence was already recorded.")
        receipts.add(receipt)


def parse_source(raw, markdown):
    try:
        content = raw.decode("utf-8")
    except UnicodeDecodeError as error:
        raise LedgerError("Ledger is not UTF-8.") from error
    if not markdown:
        return decode(content), "", "", "\n"
    starts = list(BLOCK_START.finditer(content))
    require(len(starts) == 1, "Expected exactly one local-workflow JSON fence.")
    start = starts[0].end() + 1
    end = BLOCK_END.search(content, start)
    require(end is not None and start <= end.start(), "Unclosed local-workflow JSON fence.")
    newline = "\r\n" if content[starts[0].end() - 1:starts[0].end()] == "\r" else "\n"
    return decode(content[start:end.start()]), content[:start], content[end.start():], newline


def parse_event(raw):
    event = decode(raw)
    require(type(event) is dict and isinstance(event.get("action"), str)
            and event["action"] in EVENT_FIELDS, "Unknown event action.")
    required, optional = EVENT_FIELDS[event["action"]]
    fields(event, COMMON + " " + required, optional)
    validate_labels(event, ("criteria", "criterion_ids", "issue_terminal"))
    for key in ("goal_id", "attempt_id", "criterion_id"):
        if key in event:
            record_id(event[key])
    if "criterion_ids" in event:
        criterion_ids(event["criterion_ids"])
    if "issue_id" in event:
        require(event["issue_terminal"] is False, "The verified native issue must be nonterminal.")
        issue_id(event["issue_id"])
    if "previous_issue_id" in event:
        issue_id(event["previous_issue_id"])
    return event


def find(values, record_id, message):
    record = next((entry for entry in values if entry["id"] == record_id), None)
    require(record is not None, message)
    return record


def intake(ledger, event):
    require(not any(goal["id"] == event["goal_id"] for goal in ledger["goals"]),
            "Goal ID already exists.")
    require(not any(goal["source_ref"] == event["source_ref"] for goal in ledger["goals"]),
            "Source request already has a goal.")
    criteria = []
    for entry in records(event["criteria"]):
        fields(entry, "id label")
        validate_labels(entry)
        criteria.append({**entry, "status": "pending"})
    require(criteria, "At least one criterion is required.")
    goal = {
        "id": event["goal_id"], "title": event["title"], "status": "queued",
        "owner": event["actor"], "source_ref": event["source_ref"],
        "next_action": event["next_action"], "criteria": criteria, "attempts": [],
    }
    if "reviewer" in event:
        require(event["reviewer"] != goal["owner"], "Review must be independent of the goal owner.")
        goal["reviewer"] = event["reviewer"]
    ledger["goals"].append(goal)


def admit(goal, event):
    require(goal["status"] in {"queued", "working", "rework", "blocked"},
            "Goal must be available for an observed attempt.")
    require(not any(attempt["id"] == event["attempt_id"] for attempt in goal["attempts"]),
            "Attempt ID already exists.")
    goal["attempts"].append({
        "id": event["attempt_id"], "harness": event["harness"], "owner": event["attempt_owner"],
        "status": "running", "session_ref": event["session_ref"], "return_ref": event["return_ref"],
        "admission_ref": event["admission_ref"],
    })
    goal.update(status="working", next_action=event["next_action"])


def terminal(goal, event):
    require(event["status"] in SETTLED, "Unknown terminal attempt status.")
    attempt = find(goal["attempts"], event["attempt_id"], "Attempt does not exist.")
    require(all(attempt.get(key) == event[key] for key in ("session_ref", "return_ref")),
            "Terminal session or return reference does not match the attempt.")
    evidence = {key: event[key] for key in ("status", "receipt_ref", "result_ref") if key in event}
    if attempt["status"] in SETTLED:
        require(all(attempt.get(key) == evidence.get(key)
                    for key in ("status", "receipt_ref", "result_ref")),
                "Conflicting terminal attempt evidence.")
        return False
    require(attempt["status"] == "running", "Attempt must be observed as running before terminal update.")
    require(attempt.get("admission_ref") != event["receipt_ref"],
            "Terminal receipt must identify a distinct observation.")
    attempt.update(evidence)
    if goal["status"] not in {"paused", "rework"}:
        goal.update(status="working", next_action=event["next_action"])
    return True


def ready_for_review(goal):
    require(all(item["status"] == "evidenced" for item in goal["criteria"]),
            "Record evidence for each criterion before review.")
    require(all(attempt["status"] in SETTLED for attempt in goal["attempts"]),
            "Settle all recorded attempts before review.")
    require(goal.get("reviewer"), "No independent reviewer is named for this goal.")


def review(goal, event):
    require(independent(goal, event["actor"]), "A reviewer must be independent of implementation owners.")
    require(goal["status"] == "verifying" and goal.get("artifact_revision") == event["artifact_revision"],
            "Review does not match the submitted artifact revision.")
    if event["action"] == "rework":
        record_rework(goal, event, event["actor"])
        return
    ready_for_review(goal)
    for criterion in goal["criteria"]:
        criterion["status"] = "accepted"
    goal.update(status="accepted", next_action=event["next_action"], acceptance={
        "owner": event["actor"], "revision": event["artifact_revision"],
        "evidence_ref": event["evidence_ref"],
    })


def record_rework(goal, event, reviewer):
    require(independent(goal, reviewer), "A reviewer must be independent of implementation owners.")
    affected = criterion_ids(event["criterion_ids"])
    for criterion in goal["criteria"]:
        if criterion["id"] in affected:
            criterion.pop("evidence_ref", None)
            criterion["status"] = "pending"
    goal.setdefault("rework_history", []).append({
        "owner": reviewer, "revision": event["artifact_revision"],
        "evidence_ref": event["evidence_ref"], "criterion_ids": event["criterion_ids"],
    })
    goal.pop("artifact_revision", None)
    goal.update(status="rework", next_action=event["next_action"])


def apply(ledger, event):
    require(event["expected_revision"] == ledger["source_revision"],
            "Stale source revision. Read the current project ledger and reconcile.")
    action = event["action"]
    if action == "intake":
        intake(ledger, event)
        return True

    goal = find(ledger["goals"], event["goal_id"], "Goal does not exist.")
    reviewer_action = action in {"accept", "rework"}
    require(event["actor"] == (goal.get("reviewer") if reviewer_action else goal["owner"]),
            "Actor does not match the recorded owner or named reviewer for this action.")
    require(goal["status"] != "accepted" or action in {"terminal", "rebind-issue"},
            "Accepted goal is closed.")

    if action == "bind-issue":
        require("issue_id" not in goal, "Goal already has a bound issue.")
        goal["issue_id"] = event["issue_id"]
    elif action == "rebind-issue":
        require(goal.get("issue_id") == event["previous_issue_id"],
                "Previous issue ID does not match the current binding.")
        require(event["issue_id"] != event["previous_issue_id"], "Replacement issue must be distinct.")
        goal.update(issue_id=event["issue_id"], issue_binding_ref=event["evidence_ref"])
    elif action == "name-reviewer":
        require("reviewer" not in goal, "Goal already has a named reviewer.")
        require(event["reviewer"] != goal["owner"], "Review must be independent of the goal owner.")
        goal["reviewer"] = event["reviewer"]
    elif action == "plan":
        goal["next_action"] = event["next_action"]
    elif action == "admit":
        admit(goal, event)
    elif action == "terminal":
        return terminal(goal, event)
    elif action == "evidence":
        require(goal["status"] in {"queued", "working", "rework", "blocked"},
                "Goal must be available to receive criterion evidence.")
        criterion = find(goal["criteria"], event["criterion_id"], "Criterion does not exist.")
        criterion.update(status="evidenced", evidence_ref=event["evidence_ref"])
    elif action == "submit-review":
        require(goal["status"] in {"queued", "working", "rework", "blocked"},
                "Goal must be available to submit for review.")
        ready_for_review(goal)
        goal.update(status="verifying", artifact_revision=event["artifact_revision"],
                    next_action=event["next_action"])
    elif reviewer_action:
        review(goal, event)
    elif action == "request-rework":
        require(goal["status"] in {"queued", "working", "rework"},
                "Owner must record early rework before final review submission.")
        record_rework(goal, event, event["reviewer"])
    elif action == "pause":
        require(goal["status"] != "paused", "Goal is already paused.")
        goal.update(status="paused", next_action=event["next_action"])
    elif action == "resume":
        require(goal["status"] == "paused", "Goal is not paused.")
        status = event["status"]
        if "artifact_revision" in goal:
            choices = {"verifying"}
        elif any(attempt["status"] not in SETTLED for attempt in goal["attempts"]):
            choices = {"working"}
        else:
            choices = {"queued", "working", "rework", "blocked"}
        require(status in choices, "Resume status does not match the retained workflow state.")
        goal.update(status=status, next_action=event["next_action"])
    return True


def sync_replace(path, directory_fd, source_stat, output):
    # Holding the directory lock across rename keeps subsequent invocations off the old inode.
    descriptor, temporary = tempfile.mkstemp(dir=path.parent, prefix=".local-workflow-")
    try:
        with os.fdopen(descriptor, "wb") as target:
            if os.fstat(target.fileno()).st_gid != source_stat.st_gid:
                os.fchown(target.fileno(), -1, source_stat.st_gid)
            target.write(output)
            target.flush()
            os.fchmod(target.fileno(), stat.S_IMODE(source_stat.st_mode))
            os.fsync(target.fileno())

        latest = os.stat(path, follow_symlinks=False)
        keys = ("st_dev", "st_ino", "st_size", "st_mtime_ns", "st_ctime_ns")
        require(all(getattr(source_stat, key) == getattr(latest, key) for key in keys),
                "Ledger changed during the operation. Reconcile the current source and retry.")
        os.replace(temporary, path)
        try:
            os.fsync(directory_fd)
        except OSError:
            return "durability_uncertain"
        return "updated"
    finally:
        try:
            os.unlink(temporary)
        except FileNotFoundError:
            pass


def update(path, event):
    path = path.parent.resolve(strict=True) / path.name
    directory_fd = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
    try:
        directory_stat = os.fstat(directory_fd)
        require(directory_stat.st_uid == os.geteuid() and not directory_stat.st_mode & 0o022,
                "Ledger directory must be owner-controlled and protected from other writers.")
        fcntl.flock(directory_fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        file_fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(file_fd, "rb") as source:
            source_stat = os.fstat(source.fileno())
            require(stat.S_ISREG(source_stat.st_mode) and source_stat.st_uid == os.geteuid()
                    and source_stat.st_nlink == 1 and not source_stat.st_mode & 0o022,
                    "Ledger must be an owner-controlled, unshared regular file.")
            raw = source.read(LEDGER_LIMIT + 1)
        require(len(raw) <= LEDGER_LIMIT, "Ledger exceeds the supported size.")
        ledger, before, after, newline = parse_source(raw, path.name.endswith(".md"))
        validate_ledger(ledger)
        changed = apply(ledger, event)
        if not changed:
            return "unchanged", ledger["source_revision"]

        ledger["source_revision"] = str(uuid.uuid4())
        ledger["observed_at"] = datetime.now(timezone.utc).isoformat().replace("+00:00", "Z")
        validate_ledger(ledger)
        rendered = json.dumps(ledger, ensure_ascii=False, indent=2).replace("\n", newline)
        output = (before + rendered + newline + after).encode("utf-8")
        require(len(output) <= LEDGER_LIMIT, "Updated ledger exceeds the supported size.")
        return sync_replace(path, directory_fd, source_stat, output), ledger["source_revision"]
    finally:
        os.close(directory_fd)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("ledger", type=Path, help="Existing owner-controlled Markdown or JSON ledger")
    args = parser.parse_args()
    try:
        raw = sys.stdin.buffer.read(EVENT_LIMIT + 1)
        require(len(raw) <= EVENT_LIMIT, "Event exceeds the supported size.")
        status, revision = update(args.ledger, parse_event(raw))
        result = {"status": status, "source_revision": revision}
        if status == "durability_uncertain":
            result["error"] = "Ledger was replaced. Verify current revision before any retry."
        print(json.dumps(result))
        return 2 if status == "durability_uncertain" else 0
    except LedgerError as error:
        print(json.dumps({"status": "rejected", "error": str(error)}))
    except OSError as error:
        message = ("Ledger directory is busy. Reconcile the source before retrying."
                   if error.errno in {errno.EACCES, errno.EAGAIN} and isinstance(error, BlockingIOError)
                   else "Cannot safely access or replace the owner-controlled ledger.")
        print(json.dumps({"status": "rejected", "error": message}))
    return 1


if __name__ == "__main__":
    raise SystemExit(main())
