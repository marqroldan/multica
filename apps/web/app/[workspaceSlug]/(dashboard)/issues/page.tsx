"use client";

import { Suspense } from "react";
import { IssuesPage } from "@multica/views/issues/components";
import { ErrorBoundary } from "@multica/ui/components/common/error-boundary";
import { LocalWorkflowPanel } from "@/features/local-workflow/local-workflow-panel";
import { useIssueViewUrlSync } from "../../../../platform/use-issue-view-url-sync";

const localWorkflowEnabled = process.env.NEXT_PUBLIC_MULTICA_LOCAL_WORKFLOW === "1";

function IssueViewUrlSync() {
  // useSearchParams requires a Suspense boundary in the app router.
  useIssueViewUrlSync({ scope_type: "workspace" });
  return null;
}

export default function Page() {
  return (
    <ErrorBoundary>
      <Suspense fallback={null}>
        <IssueViewUrlSync />
      </Suspense>
      <IssuesPage afterHeader={localWorkflowEnabled ? <LocalWorkflowPanel /> : undefined} />
    </ErrorBoundary>
  );
}
