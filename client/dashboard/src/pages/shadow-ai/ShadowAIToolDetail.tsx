import { IdentityLink } from "@/components/identity-link";
import { InlineEmptyState } from "@/components/inline-empty-state";
import { Page } from "@/components/page-layout";
import { RequireScope } from "@/components/require-scope";
import { useOrganization } from "@/contexts/Auth";
import { orgAdminReadCheck } from "@/lib/demo";
import { AIToolDecisionSheet } from "@/components/shadow-ai/AIToolDecisionSheet";
import { DETECTION_EVIDENCE_COLUMNS } from "@/components/shadow-ai/detectionColumns";
import { useRoutes } from "@/routes";
import { ErrorAlert } from "@/components/ui/Alert";
import { Button } from "@/components/ui/Button";
import { SkeletonTable } from "@/components/ui/SkeletonTable";
import { type Column, Table } from "@/components/ui/Table";
import { Text } from "@/components/ui/Text";
import { shadowAIBreadcrumbSubstitutions } from "@/pages/shadow-ai/tabs";
import type { AIDetectionDevice } from "@gram/client/models/components/aidetectiondevice.js";
import type { AIDetectionUser } from "@gram/client/models/components/aidetectionuser.js";
import { useAiDetectionUsers } from "@gram/client/react-query/aiDetectionUsers.js";
import { useState } from "react";
import { Link, useParams, useSearchParams } from "react-router";
import { detectionTargetId } from "./detection-link";
import { ArrowLeft } from "lucide-react";

// The identity page's Shadow AI table turned around: there, one person and
// a row per tool; here, one tool and a row per person, with the same
// evidence columns after the first.
const COLUMNS: Column<AIDetectionUser>[] = [
  {
    key: "user",
    header: "User",
    width: "1.2fr",
    render: (user) => (
      <Text small className="truncate font-medium">
        <IdentityLink identifier={{ email: user.userEmail }}>
          {user.userEmail}
        </IdentityLink>
      </Text>
    ),
  },
  ...DETECTION_EVIDENCE_COLUMNS,
];

type DeviceEvidenceRow = {
  user: AIDetectionUser;
  device: AIDetectionDevice | null;
};

const DEVICE_COLUMNS: Column<DeviceEvidenceRow>[] = [
  {
    key: "user",
    header: "User",
    width: "1.2fr",
    render: ({ user }) => (
      <Text small className="truncate font-medium">
        <IdentityLink identifier={{ email: user.userEmail }}>
          {user.userEmail}
        </IdentityLink>
      </Text>
    ),
  },
  {
    key: "deviceSerial",
    header: "Device serial",
    width: "1.2fr",
    render: ({ user, device }) =>
      device ? (
        <Text small mono title={device.deviceSerial}>
          {device.deviceSerial.trim() || "Unknown serial"}
        </Text>
      ) : (
        <Text small muted>
          {user.deviceCount === 0
            ? "No device serials reported for these detections."
            : "Device details unavailable."}
        </Text>
      ),
  },
  ...DETECTION_EVIDENCE_COLUMNS.filter(
    (column) => column.key !== "devices",
  ).map((column): Column<DeviceEvidenceRow> => ({
    key: column.key,
    header: column.header,
    width: column.width,
    render: ({ device }) =>
      device ? (
        column.render?.({ ...device, deviceCount: 1 })
      ) : (
        <Text small muted>
          —
        </Text>
      ),
  })),
];

// The evidence names people across the organization; gate before reading it.
export default function ShadowAIToolDetail(): JSX.Element {
  const { targetId: routeTargetId = "" } = useParams<{ targetId: string }>();
  const [searchParams] = useSearchParams();
  const targetId = detectionTargetId(routeTargetId, searchParams);
  const organization = useOrganization();
  return (
    <RequireScope check={orgAdminReadCheck(organization)} level="page">
      <ShadowAIToolDetailPage
        key={targetId}
        targetId={targetId}
        routeTargetId={routeTargetId}
      />
    </RequireScope>
  );
}

function ShadowAIToolDetailPage({
  targetId,
  routeTargetId,
}: {
  targetId: string;
  routeTargetId: string;
}): JSX.Element {
  const routes = useRoutes();
  const [cursors, setCursors] = useState<string[]>([]);
  const afterEmail = cursors[cursors.length - 1];
  const usersQuery = useAiDetectionUsers({ targetId, afterEmail }, undefined, {
    enabled: targetId.length > 0,
    throwOnError: false,
  });
  const nextCursor =
    usersQuery.isSuccess && !usersQuery.isPlaceholderData
      ? usersQuery.data?.nextCursor
      : undefined;
  const detection = usersQuery.data?.detection;
  const users = usersQuery.data?.users ?? [];
  const devices = users.flatMap<DeviceEvidenceRow>((user) =>
    user.devices?.length
      ? user.devices.map((device) => ({ user, device }))
      : [{ user, device: null }],
  );
  // Until the row is back, or when it never comes, the page goes by the id.
  const title = detection?.displayName ?? targetId;
  // The breadcrumb instead leaves its segment unresolved while the row
  // loads, which the header renders as a placeholder rather than the raw id
  // that the name then replaces; only a failed read settles on the id.
  const crumb = usersQuery.isError ? targetId : detection?.displayName;
  const [deciding, setDeciding] = useState(false);
  // A local model never connects to the gateway, so there is nothing to
  // decide about it, the same reason the Local Models tab records no decision.
  const canDecide =
    detection !== undefined && detection.category !== "local_model";

  let content: JSX.Element;
  if (usersQuery.isPending) {
    content = <SkeletonTable />;
  } else if (usersQuery.isError) {
    content = (
      <div className="space-y-3">
        <ErrorAlert
          title="Unable to load Shadow AI detections"
          error={usersQuery.error}
        />
        <Button
          onClick={() => void usersQuery.refetch()}
          disabled={usersQuery.isFetching}
        >
          Retry
        </Button>
      </div>
    );
  } else if (users.length === 0) {
    content = (
      <InlineEmptyState
        icon="radar"
        heading={afterEmail ? "No more detected users" : "No detected users"}
        description={
          afterEmail
            ? "No additional users were found. Return to the previous page to view earlier detections."
            : "No enrolled device has reported this tool."
        }
        orientation="horizontal"
      />
    );
  } else {
    content = (
      <div className="space-y-8">
        <section aria-label="Users" className="overflow-x-auto">
          <Table
            columns={COLUMNS}
            data={users}
            rowKey={(user) => user.userEmail}
            // The key is the user's email: keep it out of the DOM.
            exposeRowKey={false}
            className="min-w-[820px]"
          />
        </section>
        <section aria-label="Device evidence" className="space-y-3">
          <h2 className="text-base font-medium">Devices</h2>
          {users.some((user) => user.devicesTruncated) && (
            <Text small muted>
              Device evidence is limited to ten serials per user. User summaries
              show the full observed device counts.
            </Text>
          )}
          <div className="overflow-x-auto">
            <Table
              columns={DEVICE_COLUMNS}
              data={devices}
              rowKey={({ user, device }) =>
                JSON.stringify([user.userEmail, device?.deviceSerial ?? null])
              }
              // The key holds an email and a device serial: keep it out of
              // the DOM.
              exposeRowKey={false}
              className="min-w-[960px]"
            />
          </div>
        </section>
      </div>
    );
  }

  // No area eyebrow on the title, as on the tab pages this is reached from.
  return (
    <Page>
      <Page.Header>
        <Page.Header.Breadcrumbs
          substitutions={{
            ...shadowAIBreadcrumbSubstitutions,
            [routeTargetId]: crumb,
          }}
        />
      </Page.Header>
      <Page.Body fullHeight className="pb-8">
        <div className="flex">
          <Button asChild variant="tertiary" size="sm">
            <Link to={`${routes.shadowMCP.href()}?tab=ai`}>
              <ArrowLeft className="size-4" aria-hidden="true" />
              <Button.Text>Back to Shadow AI</Button.Text>
            </Link>
          </Button>
        </div>
        <Page.Section>
          <Page.Section.Title area="">{title}</Page.Section.Title>
          <Page.Section.Description>
            Users and devices this tool was detected for, from device-agent
            scans across the organization. Devices are identified by their
            reported hardware serial.
          </Page.Section.Description>
          <Page.Section.CTA>
            {canDecide && (
              <RequireScope scope="org:admin" level="component">
                <Button onClick={() => setDeciding(true)}>Decide access</Button>
              </RequireScope>
            )}
          </Page.Section.CTA>
          <Page.Section.Body>
            <AIToolDecisionSheet
              detection={detection ?? null}
              open={deciding}
              onOpenChange={setDeciding}
            />
            <div className="space-y-8">
              {content}
              {(cursors.length > 0 || nextCursor) && (
                <nav aria-label="User evidence pages" className="flex gap-2">
                  <Button
                    variant="tertiary"
                    disabled={cursors.length === 0}
                    onClick={() =>
                      setCursors((previous) => previous.slice(0, -1))
                    }
                  >
                    Previous users
                  </Button>
                  <Button
                    variant="tertiary"
                    disabled={!nextCursor}
                    onClick={() => {
                      const next = nextCursor;
                      if (next) setCursors((previous) => [...previous, next]);
                    }}
                  >
                    Next users
                  </Button>
                </nav>
              )}
            </div>
          </Page.Section.Body>
        </Page.Section>
      </Page.Body>
    </Page>
  );
}
