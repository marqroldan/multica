"use client";

import { useId, useRef } from "react";
import { useQuery } from "@tanstack/react-query";
import { useAuthStore } from "@multica/core/auth";
import { useWorkspaceId } from "@multica/core/hooks";
import { matchLocale } from "@multica/core/i18n";
import { issueRouteRef, useWorkspacePaths } from "@multica/core/paths";
import { Badge } from "@multica/ui/components/ui/badge";
import { Button } from "@multica/ui/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@multica/ui/components/ui/collapsible";
import { ChevronRight } from "@multica/ui/icons";
import { cn } from "@multica/ui/lib/utils";
import { AppLink } from "@multica/views/navigation";
import { useT } from "@multica/views/i18n";
import { getLocalWorkflow, type WorkflowGoal } from "./local-workflow-api";
import { workflowCopy, type WorkflowCopy } from "./local-workflow-copy";

function DisclosureChevron() {
  return (
    <ChevronRight
      aria-hidden="true"
      className="size-4 shrink-0 transition-transform duration-[180ms] ease-[cubic-bezier(0.23,1,0.32,1)] group-aria-expanded/disclosure:rotate-90 motion-reduce:transition-none"
    />
  );
}

function GoalDetails({ goal, copy }: { goal: WorkflowGoal; copy: WorkflowCopy }) {
  return (
    <div className="grid gap-4 px-3 pb-3 text-label [overflow-wrap:anywhere]">
      <dl className="grid gap-2 sm:grid-cols-2">
        <div>
          <dt className="text-muted-foreground">{copy.source}</dt>
          <dd>{goal.source_ref}</dd>
        </div>
        {goal.reviewer && (
          <div><dt className="text-muted-foreground">{copy.reviewer}</dt><dd>{goal.reviewer}</dd></div>
        )}
        {goal.artifact_revision && (
          <div><dt className="text-muted-foreground">{copy.artifactRevision}</dt><dd>{goal.artifact_revision}</dd></div>
        )}
      </dl>
      <div className="grid gap-1">
        <h4 className="font-medium">{copy.criteria}</h4>
        {goal.criteria.length ? (
          <ul className="grid gap-2">
            {goal.criteria.map((criterion) => (
              <li key={criterion.id} className="grid gap-1">
                <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
                  <span className="min-w-0">{criterion.label}</span>
                  <Badge variant="outline">{copy.status[criterion.status]}</Badge>
                </div>
                {criterion.evidence_ref && (
                  <dl>
                    <dt className="text-muted-foreground">{copy.evidence}</dt>
                    <dd>{criterion.evidence_ref}</dd>
                  </dl>
                )}
              </li>
            ))}
          </ul>
        ) : <p className="text-muted-foreground">{copy.noCriteria}</p>}
      </div>
      <div className="grid gap-1">
        <h4 className="font-medium">{copy.attempts}</h4>
        {goal.attempts.length ? (
          <ul className="grid gap-2">
            {goal.attempts.map((attempt) => (
              <li key={attempt.id} className="grid gap-1">
                <p className="font-medium">{attempt.harness} · {attempt.id}</p>
                <dl className="grid gap-1 sm:grid-cols-2">
                  <div><dt className="text-muted-foreground">{copy.owner}</dt><dd>{attempt.owner}</dd></div>
                  <div><dt className="text-muted-foreground">{copy.state}</dt><dd>{attempt.status}</dd></div>
                  {attempt.session_ref && (
                    <div><dt className="text-muted-foreground">{copy.session}</dt><dd>{attempt.session_ref}</dd></div>
                  )}
                  {attempt.result_ref && (
                    <div><dt className="text-muted-foreground">{copy.result}</dt><dd>{attempt.result_ref}</dd></div>
                  )}
                  {attempt.return_ref && (
                    <div><dt className="text-muted-foreground">{copy.returnRoute}</dt><dd>{attempt.return_ref}</dd></div>
                  )}
                  {attempt.admission_ref && (
                    <div><dt className="text-muted-foreground">{copy.admissionReceipt}</dt><dd>{attempt.admission_ref}</dd></div>
                  )}
                  {attempt.receipt_ref && (
                    <div><dt className="text-muted-foreground">{copy.terminalReceipt}</dt><dd>{attempt.receipt_ref}</dd></div>
                  )}
                </dl>
              </li>
            ))}
          </ul>
        ) : <p className="text-muted-foreground">{copy.noAttempts}</p>}
      </div>
      {Boolean(goal.rework_history?.length) && (
        <div className="grid gap-2">
          <h4 className="font-medium">{copy.reworkHistory}</h4>
          <ol className="grid gap-3">
            {goal.rework_history?.map((decision, index) => (
              <li key={index} className="rounded-md border border-border p-2">
                <dl className="grid gap-2 sm:grid-cols-2">
                  <div><dt className="text-muted-foreground">{copy.reviewer}</dt><dd>{decision.owner}</dd></div>
                  <div><dt className="text-muted-foreground">{copy.reviewedRevision}</dt><dd>{decision.revision}</dd></div>
                  <div><dt className="text-muted-foreground">{copy.evidence}</dt><dd>{decision.evidence_ref}</dd></div>
                  <div>
                    <dt className="text-muted-foreground">{copy.affectedCriteria}</dt>
                    <dd><ul>{decision.criterion_ids.map((id) => <li key={id}>{id}</li>)}</ul></dd>
                  </div>
                </dl>
              </li>
            ))}
          </ol>
        </div>
      )}
      {goal.acceptance && (
        <div className="grid gap-1">
          <h4 className="font-medium">{copy.acceptance}</h4>
          <dl className="grid gap-1 sm:grid-cols-2">
            <div><dt className="text-muted-foreground">{copy.owner}</dt><dd>{goal.acceptance.owner}</dd></div>
            <div><dt className="text-muted-foreground">{copy.acceptedRevision}</dt><dd>{goal.acceptance.revision}</dd></div>
            <div><dt className="text-muted-foreground">{copy.evidence}</dt><dd>{goal.acceptance.evidence_ref}</dd></div>
          </dl>
        </div>
      )}
    </div>
  );
}

function GoalRow({ goal, copy }: { goal: WorkflowGoal; copy: WorkflowCopy }) {
  const paths = useWorkspacePaths();
  const linkState = goal.issue_link_state;
  const identifier = linkState === "unavailable" ? undefined : goal.issue_identifier;
  const showLinkedIssue = Boolean(identifier || linkState);
  return (
    <li className="rounded-lg border border-border bg-background">
      <Collapsible>
        <div className={cn("grid gap-3 p-3", showLinkedIssue && "sm:grid-cols-[minmax(0,1fr)_minmax(0,35%)] sm:items-start")}>
          <div className="grid min-w-0 gap-2">
            <h3>
              <CollapsibleTrigger
                render={<Button variant="ghost" size="sm" className="group/disclosure h-auto min-h-11 w-full justify-start whitespace-normal text-start md:min-h-8" />}
              >
                <DisclosureChevron />
                <span className="min-w-0 [overflow-wrap:anywhere]">{goal.title}</span>
              </CollapsibleTrigger>
            </h3>
            <dl className="grid gap-2 text-label [overflow-wrap:anywhere] sm:grid-cols-[minmax(0,1fr)_minmax(0,2fr)]">
              <div>
                <dt className="text-muted-foreground">{copy.goalStatus}</dt>
                <dd><Badge variant="outline" className="h-auto min-h-5 max-w-full whitespace-normal">{copy.status[goal.status]}</Badge></dd>
              </div>
              <div><dt className="text-muted-foreground">{copy.owner}</dt><dd>{goal.owner}</dd></div>
              <div className="sm:col-span-2"><dt className="text-muted-foreground">{copy.nextAction}</dt><dd>{goal.next_action}</dd></div>
            </dl>
          </div>
          {showLinkedIssue && (
            <dl className="grid min-w-0 gap-1 border-t border-border pt-3 text-label [overflow-wrap:anywhere] sm:border-t-0 sm:border-s sm:pt-0 sm:ps-3">
              <dt className="text-muted-foreground">{copy.linkedIssue}</dt>
              <dd className="grid justify-items-start gap-1">
                {identifier && (
                  <AppLink
                    href={paths.issueDetail(issueRouteRef({ id: goal.issue_id ?? identifier, identifier }))}
                    className="inline-flex min-h-11 min-w-0 max-w-full items-center rounded-sm underline underline-offset-4 focus-visible:outline-2 focus-visible:outline-ring md:min-h-8"
                  >
                    {identifier}
                  </AppLink>
                )}
                {linkState && <p>{copy.issueLinkState[linkState]}</p>}
              </dd>
            </dl>
          )}
        </div>
        <CollapsibleContent>
          <GoalDetails goal={goal} copy={copy} />
        </CollapsibleContent>
      </Collapsible>
    </li>
  );
}

export function LocalWorkflowPanel() {
  const workspaceId = useWorkspaceId();
  const userId = useAuthStore((state) => state.user?.id);
  const { i18n } = useT();
  const locale = matchLocale([i18n.resolvedLanguage ?? "en"]);
  const copy = workflowCopy[locale];
  const titleId = useId();
  const refreshInProgress = useRef(false);
  const { data, isError, isFetching, refetch } = useQuery({
    queryKey: ["local-workflow", workspaceId, userId],
    queryFn: ({ signal }) => getLocalWorkflow(workspaceId, signal),
    enabled: Boolean(userId),
    retry: false,
    staleTime: 30_000,
    gcTime: 0,
    refetchOnWindowFocus: true,
  });

  if (!userId || (!isError && !data)) return null;

  async function refresh() {
    if (refreshInProgress.current) return;
    refreshInProgress.current = true;
    try {
      await refetch({ cancelRefetch: false });
    } finally {
      refreshInProgress.current = false;
    }
  }

  return (
    <section className="shrink-0 border-b border-border bg-page-canvas px-4 py-1">
      <Collapsible>
        <div className="flex flex-wrap items-center justify-between gap-x-3">
          <h2 id={titleId}>
            <CollapsibleTrigger
              render={<Button variant="ghost" size="sm" className="group/disclosure h-auto min-h-11 whitespace-normal text-start md:min-h-8" />}
            >
              <DisclosureChevron />
              {copy.title}
            </CollapsibleTrigger>
          </h2>
          <span role="status" className="text-label text-muted-foreground">
            {isFetching ? copy.loading : isError ? copy.unavailable : null}
          </span>
        </div>
        <CollapsibleContent>
          <div
            role="region"
            aria-labelledby={titleId}
            tabIndex={0}
            className="grid max-h-[min(50dvh,28rem)] gap-3 overflow-y-auto rounded-md p-2 focus-visible:outline-2 focus-visible:outline-ring"
          >
            <div className="flex flex-wrap items-center justify-between gap-2 text-label">
              {data && !isError && (
                <dl className="grid min-w-0 gap-x-4 gap-y-1 [overflow-wrap:anywhere] sm:grid-cols-2">
                  <div>
                    <dt className="text-muted-foreground">{copy.observed}</dt>
                    <dd>
                      <time dateTime={data.observed_at}>
                        {new Intl.DateTimeFormat(locale, { dateStyle: "medium", timeStyle: "short" }).format(new Date(data.observed_at))}
                      </time>
                    </dd>
                  </div>
                  <div><dt className="text-muted-foreground">{copy.revision}</dt><dd>{data.source_revision}</dd></div>
                </dl>
              )}
              {isError && <p>{copy.loadError}</p>}
              <Button type="button" variant="outline" size="sm" className="min-h-11 md:min-h-8" disabled={isFetching} onClick={refresh}>
                {isError ? copy.retry : copy.refresh}
              </Button>
            </div>
            {data && !isError && (
              data.goals.length ? (
                <ul className="grid gap-2">
                  {data.goals.map((goal) => <GoalRow key={goal.id} goal={goal} copy={copy} />)}
                </ul>
              ) : <p className="text-label text-muted-foreground">{copy.empty}</p>
            )}
          </div>
        </CollapsibleContent>
      </Collapsible>
    </section>
  );
}
