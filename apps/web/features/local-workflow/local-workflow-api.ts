import { ApiError, api, parseWithFallback } from "@multica/core/api";
import { z } from "zod";

const endpoint = "/api/local-workflow";
const requiredText = z.string().refine((value) => value.trim().length > 0 && !/[\uFEFF\uFFFD]/u.test(value));
const goalStatus = z.enum(["queued", "working", "verifying", "rework", "blocked", "paused", "accepted"]);
const criterionStatus = z.enum(["pending", "evidenced", "accepted"]);

const workflowSchema = z.object({
  source_revision: requiredText,
  observed_at: z.iso.datetime({ offset: true }),
  goals: z.array(z.object({
    id: requiredText,
    title: requiredText,
    status: goalStatus.or(requiredText.transform(() => "unknown" as const)),
    owner: requiredText,
    reviewer: requiredText.optional(),
    artifact_revision: requiredText.optional(),
    next_action: requiredText,
    issue_identifier: requiredText.optional(),
    issue_id: z.uuid().optional(),
    issue_link_state: z.enum(["unavailable", "archived", "terminal_pending"]).optional(),
    source_ref: requiredText,
    criteria: z.array(z.object({
      id: requiredText,
      label: requiredText,
      status: criterionStatus.or(requiredText.transform(() => "unknown" as const)),
      evidence_ref: requiredText.optional(),
    })),
    attempts: z.array(z.object({
      id: requiredText,
      harness: requiredText,
      owner: requiredText,
      status: requiredText,
      session_ref: requiredText.optional(),
      result_ref: requiredText.optional(),
      return_ref: requiredText.optional(),
      admission_ref: requiredText.optional(),
      receipt_ref: requiredText.optional(),
    })),
    rework_history: z.array(z.object({
      owner: requiredText,
      revision: requiredText,
      evidence_ref: requiredText,
      criterion_ids: z.array(requiredText),
    })).optional(),
    acceptance: z.object({
      owner: requiredText,
      revision: requiredText,
      evidence_ref: requiredText,
    }).optional(),
  })),
});

export type WorkflowSnapshot = z.infer<typeof workflowSchema>;
export type WorkflowGoal = WorkflowSnapshot["goals"][number];

export async function getLocalWorkflow(workspaceId: string, signal: AbortSignal) {
  let response: unknown;
  try {
    response = await api.request(endpoint, {
      headers: { "X-Workspace-Slug": "", "X-Workspace-ID": workspaceId },
      cache: "no-store",
      signal,
    });
  } catch (error) {
    if (error instanceof ApiError && error.status === 404) return null;
    throw error;
  }

  const snapshot = parseWithFallback<WorkflowSnapshot | null>(response, workflowSchema, null, {
    endpoint: `GET ${endpoint}`,
  });
  if (!snapshot) throw new Error("Invalid local workflow snapshot");
  return snapshot;
}
