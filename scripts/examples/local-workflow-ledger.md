# Local workflow ledger

A project owner can use `scripts/local-workflow-ledger.py` to apply a single event to the project's existing canonical ledger. Keep the workflow in a UTF-8 JSON file or use a `.md` file with one fenced block labeled `local-workflow`. The Markdown markers must be unindented, with no trailing spaces and no label on the closing fence. The source file limit is 1 MiB. The root object contains `source_revision`, `observed_at` and `goals`. An empty ledger can start with an owner-chosen revision string, an RFC 3339 observation timestamp and an empty `goals` array. Goal, criterion and attempt IDs cannot contain whitespace or control characters.

Labels and references use nonempty single-line text up to 2,048 characters. They exclude leading and trailing whitespace, control characters, unpaired surrogates, U+FEFF, and U+FFFD.

## Show the ledger in Multica

Start the local backend with `MULTICA_LISTEN_HOST=127.0.0.1`, `MULTICA_LOCAL_WORKFLOW_FILE` set to the ledger's absolute path, and `MULTICA_LOCAL_WORKFLOW_WORKSPACE_ID` set to the workspace UUID. Allow the backend process to read the ledger. For a container, mount the containing directory read-only so the backend sees atomic file replacements.

Start the web app with `NEXT_PUBLIC_MULTICA_LOCAL_WORKFLOW=1`. In the configured workspace, open **Issues** and expand **Local workflow**. The panel shows the source timestamp, owner and next action, and the native issue when the reader has access to the link. Use **Refresh** after writing a ledger event. The configured workspace's human members can read the published goal fields. Keep native message bodies and credentials out of the ledger.

For an issue that represents a project-owned goal, disable pull request auto-completion when creating the issue. Bind its workspace-scoped UUID. Multica resolves the current display identifier. The project's recorded reviewer controls acceptance.

## Apply an event

Run on a local filesystem with Python 3 under the account that owns the ledger file. Run from the repository root with the current project's actual ledger path and an event JSON file prepared by the trusted operator.

```sh
python3 scripts/local-workflow-ledger.py "$ledger_path" < "$event_path"
```

Every event contains `action`, `expected_revision`, `goal_id` and `actor`. Use the exact current `source_revision` for `expected_revision`. Use an actor label from the project record for existing goals. The owner sets the first actor label on intake. OS file ownership and authorization to operate the ledger establish trust. Actor labels describe the recorded roles. The command relies on the operator to verify identities, native enrollment, exact receipt correlation and access to the referenced evidence.

| Action | Additional event fields | Effect |
|---|---|---|
| `intake` | `title`, `source_ref`, `criteria`, `next_action`, optional `reviewer` | Add one queued goal for the original request. Supply a stable reference to that request and a nonempty array of `{id,label}` criteria with observable outcomes. |
| `bind-issue` | `issue_id`, `issue_terminal` | Bind an existing issue to one goal by its canonical, nonzero UUID. Verify the issue belongs to the configured workspace and is nonterminal, then supply `issue_terminal: false`. A terminal target is rejected. |
| `rebind-issue` | `previous_issue_id`, `issue_id`, `issue_terminal`, `evidence_ref` | Replace a missing mirror. Verify the old issue is missing and the replacement is in the same workspace and nonterminal. Supply the exact previous UUID, `issue_terminal: false`, and an immutable reference to the verification. The reference stays on the current binding. |
| `name-reviewer` | `reviewer` | Record the independent reviewer once on a goal that has no reviewer. |
| `plan` | `next_action` | Record the owner's next action without changing goal status or review history. |
| `admit` | `attempt_id`, `harness`, `attempt_owner`, `session_ref`, `return_ref`, `admission_ref`, `next_action` | Record an already admitted attempt from the existing execution owner. Use its exact session, correlated return handle and native admission receipt. The execution owner controls admission concurrency. |
| `terminal` | `attempt_id`, `status`, `session_ref`, `return_ref`, `receipt_ref`, `next_action`, optional `result_ref` | Record a new terminal receipt for the matching attempt and preserve its admission reference. Allowed statuses are `completed`, `failed`, `cancelled` and `detached`. An owner-authorized detachment requires evidence that the work cannot change the deliverable. A paused goal or a goal in rework keeps its status and next action. |
| `evidence` | `criterion_id`, `evidence_ref` | Attach the evidence reference for one criterion. |
| `submit-review` | `artifact_revision`, `next_action` | Pin the artifact revision and move to verifying once every criterion has evidence, attempts are settled and a reviewer is named. |
| `request-rework` | `reviewer`, `artifact_revision`, `evidence_ref`, `criterion_ids`, `next_action` | The goal owner records changes required by an independent reviewer before final submission. Record the exact reviewed artifact and immutable review reference even when criteria remain pending or attempts are active. Keep the named final reviewer and active attempts. |
| `rework` | `artifact_revision`, `evidence_ref`, `criterion_ids`, `next_action` | The named final reviewer returns the matching submitted artifact for changes. Both rework actions retain the decision in history and reset only the explicitly listed criteria. List every criterion that requires re-evaluation. |
| `accept` | `artifact_revision`, `evidence_ref`, `next_action` | Accept the submitted artifact and criteria. Retain the reviewer, accepted revision and independent review evidence reference. |
| `pause` | `next_action` | Hold goal progression while retaining its evidence. An already running attempt can still report back. |
| `resume` | `status`, `next_action` | Resume to `verifying` when an artifact is awaiting review, or `working` when an attempt is still unsettled. Otherwise choose `queued`, `working`, `rework` or `blocked` as appropriate. |

The goal owner applies owner events. For `request-rework`, the owner checks that the cited decision came from the recorded independent reviewer and matches the reviewed artifact revision. Only the named final reviewer applies `rework` and `accept`. Any reviewer must be independent of the goal owner and implementation attempt owners. Keep the native review receipt in its authoritative evidence. Store only reference metadata and decision text suitable for this ledger's readers.

Populate admission and terminal fields from the existing supervisor or native owner's authorized reports. A mailbox commit, acknowledgement, native exit, artifact receipt and project acceptance each prove different facts. Use a fresh attempt ID for actual rework. Keep the original session and return handle through terminal reconciliation and store the distinct terminal receipt in `receipt_ref`. Both receipt references stay on the attempt. Existing tools and operators handle enrollment, dispatch, returns and cancellation.

Every saved attempt requires its session, return and admission references. A `running` attempt has no terminal receipt. A `completed`, `failed`, `cancelled` or `detached` attempt requires a distinct terminal receipt. Recover missing references from the execution owner before loading older records.

On success, `status: "updated"` returns the new `source_revision`. An identical terminal observation retried against the current revision returns `status: "unchanged"`. Stale revisions, mismatched receipts, wrong actors and conflicting terminal observations return `status: "rejected"` without replacing the file. Both a successful write and an unchanged replay exit 0. Rejection exits 1. If the atomic replacement succeeded but its directory sync failed, `status: "durability_uncertain"` exits 2 and reports the replacement revision. Reconcile the current file before issuing another event.

Use an owner-controlled file and directory without group or other write permission. The operator must also control access to the path, including any filesystem ACLs. Writes preserve the Markdown outside the workflow block and the source file's POSIX mode and group. The command holds a directory lock through the same-directory atomic replacement. Route ledger changes through the command while it is active so all writes honor the lock.
