import { useRef, useState, type JSX, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link, useParams } from "@tanstack/react-router";
import type { AdminAIProduct } from "@gram/admin-client/models/components/adminaiproduct";
import { ServiceError } from "@gram/admin-client/models/errors/serviceerror";

import { CopyValue } from "@/components/CopyValue";
import { DataTable } from "@/components/data-table";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { aiProductQuery } from "@/lib/adminQueries";
import { badgeTone } from "@/lib/badgeTone";
import { errorMessage } from "@/lib/gramAdminApi";

import {
  AddDocument,
  DocumentActions,
  ProductActions,
  ReverifyDocument,
} from "./AIProductEdit";
import {
  categoryLabel,
  formatTimestamp,
  sourceLabel,
  staffLabel,
  verificationState,
} from "./aiProductLabels";

function Field({
  label,
  children,
}: {
  label: string;
  children: ReactNode;
}): JSX.Element {
  return (
    <div className="grid gap-1 py-2 text-sm sm:grid-cols-[12rem_minmax(0,1fr)] sm:gap-4">
      <dt className="text-muted-foreground">{label}</dt>
      <dd className="min-w-0">{children}</dd>
    </div>
  );
}

function Timestamp({ date }: { date: Date }): JSX.Element {
  return (
    <time
      dateTime={Number.isNaN(date.getTime()) ? undefined : date.toISOString()}
    >
      {formatTimestamp(date)}
    </time>
  );
}

function Values({
  values,
  empty,
}: {
  values: string[];
  empty: string;
}): JSX.Element {
  if (values.length === 0) {
    return <span className="text-muted-foreground">{empty}</span>;
  }
  return (
    <ul className="flex flex-wrap gap-1">
      {values.map((value) => (
        <li key={value}>
          <code className="bg-muted rounded px-1.5 py-0.5 text-xs break-all">
            {value}
          </code>
        </li>
      ))}
    </ul>
  );
}

function Overview({ product }: { product: AdminAIProduct }): JSX.Element {
  return (
    <section className="grid gap-2">
      <h2 className="text-base font-semibold">Overview</h2>
      <dl className="divide-y">
        <Field label="ID">
          <code className="text-xs break-all">{product.id}</code>
        </Field>
        <Field label="Category">{categoryLabel(product.category)}</Field>
        <Field label="Vendor key">
          <code className="text-xs break-all">{product.vendorKey}</code>
        </Field>
        <Blocks product={product} />
        <Field label="Created">
          <Timestamp date={product.createdAt} />
          <div className="text-muted-foreground">
            {sourceLabel(product.createdBy)}
          </div>
        </Field>
        <Field label="Last changed">
          <Timestamp date={product.updatedAt} />
          {product.updatedBy && (
            <div className="text-muted-foreground">
              Changed by {staffLabel(product.updatedBy)}
            </div>
          )}
        </Field>
      </dl>
    </section>
  );
}

function Blocks({ product }: { product: AdminAIProduct }): JSX.Element {
  const count = product.blockedOrganizationCount;
  return (
    <Field label="Organizations with a saved block">
      <span className="tabular-nums">{count}</span>
      {product.deleted && count > 0 && (
        <div className="text-muted-foreground">
          Deleting this AI product does not remove saved blocks.
        </div>
      )}
    </Field>
  );
}

function Signatures({ product }: { product: AdminAIProduct }): JSX.Element {
  return (
    <section className="grid gap-2">
      <div>
        <h2 className="text-base font-semibold">Device signatures</h2>
        <p className="text-muted-foreground text-sm">
          What the device agent matches on a managed machine to detect this AI
          product.
        </p>
      </div>
      <dl className="divide-y">
        <Field label="macOS app bundle IDs">
          <Values values={product.bundleIds} empty="None" />
        </Field>
        <Field label="Binary names (on PATH)">
          <Values values={product.binaries} empty="None" />
        </Field>
        <Field label="Config directories">
          <Values values={product.configDirs} empty="None" />
        </Field>
        <Field label="Process names">
          <Values values={product.processNames} empty="None" />
        </Field>
        <Field label="Version plist key">
          {product.versionPlistKey ? (
            <code className="text-xs break-all">{product.versionPlistKey}</code>
          ) : (
            <span className="text-muted-foreground">
              Default (CFBundleShortVersionString)
            </span>
          )}
        </Field>
      </dl>
    </section>
  );
}

function ClientNames({ product }: { product: AdminAIProduct }): JSX.Element {
  return (
    <section className="grid gap-2">
      <div>
        <h2 className="text-base font-semibold">
          Reported names (MCP clientInfo.name)
        </h2>
        <p className="text-muted-foreground text-sm">
          Values this AI product sends as clientInfo.name in MCP initialize. Any
          client can send any name, so these only label traffic. They never
          allow or block it.
        </p>
      </div>
      <Values values={product.clientInfoNames} empty="None" />
    </section>
  );
}

function Documents({
  product,
  onDone,
}: {
  product: AdminAIProduct;
  onDone: (notice: string) => void;
}): JSX.Element {
  // A deleted product is read-only until it is restored.
  const editable = !product.deleted;
  const onCount = product.documents.filter(
    (document) => document.enabled && !document.deleted,
  ).length;
  return (
    <section className="grid gap-2">
      <div className="space-y-1">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <h2 className="text-base font-semibold">
            Client ID metadata documents (CIMD)
          </h2>
          {editable && <AddDocument product={product} onDone={onDone} />}
        </div>
        <p className="text-muted-foreground text-sm">
          A CIMD URL is the client_id an MCP client presents at OAuth sign-in.
          Speakeasy uses these CIMDs to identify this AI product. In a URL
          pattern, each * matches one path segment.
        </p>
        <details className="text-muted-foreground text-sm">
          <summary className="cursor-pointer">About status and checks</summary>
          <p className="mt-2">
            Status is the saved setting. On means Speakeasy uses the CIMD to
            recognize this AI product at MCP sign-in, and issuers that only
            admit catalog clients admit it. Off keeps the CIMD but stops both.
            CIMDs on deleted AI products are inactive at MCP sign-in, whatever
            their status. An issuer that admits any client, or lists the URL
            itself, can still admit the client.
          </p>
          <p className="mt-2">
            Check is the result of the last time Speakeasy fetched and validated
            the live CIMD. Not checked means no check has run. Check again runs
            it now.
          </p>
        </details>
      </div>
      <div className="overflow-x-auto rounded-lg border">
        <DataTable cellPadding="condensed">
          <TableHeader className="bg-muted">
            <TableRow>
              <TableHead scope="col">Client name</TableHead>
              <TableHead scope="col">CIMD URL</TableHead>
              <TableHead scope="col">Status</TableHead>
              <TableHead scope="col">Check</TableHead>
              <TableHead scope="col">Last changed</TableHead>
              {editable && (
                <TableHead scope="col">
                  <span className="sr-only">Actions</span>
                </TableHead>
              )}
            </TableRow>
          </TableHeader>
          <DataTable.Body>
            {product.documents.length === 0 ? (
              <DataTable.NoResultsMessage className="text-muted-foreground">
                This AI product has no CIMDs.
              </DataTable.NoResultsMessage>
            ) : (
              product.documents.map((document) => {
                const check = verificationState(document);
                return (
                  <TableRow key={document.id} className="align-top">
                    <TableCell className="font-medium">
                      {document.displayName}
                    </TableCell>
                    <TableCell>
                      <div className="w-max max-w-72">
                        <CopyValue
                          label={`CIMD URL of ${document.displayName}`}
                          value={document.url}
                          className="wrap-break-word whitespace-normal!"
                        />
                        <p className="text-muted-foreground text-xs">
                          {document.isPattern ? "URL pattern" : "Exact URL"}
                        </p>
                      </div>
                    </TableCell>
                    <TableCell>
                      {document.deleted ? (
                        <Badge variant="outline" className={badgeTone.neutral}>
                          Deleted
                        </Badge>
                      ) : document.enabled ? (
                        <Badge variant="outline" className={badgeTone.success}>
                          On
                        </Badge>
                      ) : (
                        <Badge variant="outline" className={badgeTone.warning}>
                          Off
                        </Badge>
                      )}
                    </TableCell>
                    <TableCell>
                      <Badge variant="outline" className={check.tone}>
                        {check.label}
                      </Badge>
                      {editable && !document.deleted && !document.isPattern && (
                        <div>
                          <ReverifyDocument
                            key={document.id}
                            productId={product.id}
                            document={document}
                            onDone={onDone}
                          />
                        </div>
                      )}
                      {check.reason && (
                        <p className="text-muted-foreground mt-1 max-w-64 text-xs whitespace-normal">
                          {check.reason}
                        </p>
                      )}
                      {check.checkedAt && (
                        <p className="text-muted-foreground mt-1 text-xs">
                          Last checked <Timestamp date={check.checkedAt} />
                        </p>
                      )}
                      {check.code && (
                        <details className="mt-1 text-xs">
                          <summary className="text-muted-foreground cursor-pointer">
                            Error code
                          </summary>
                          <code className="break-all">{check.code}</code>
                        </details>
                      )}
                    </TableCell>
                    <TableCell className="text-muted-foreground max-w-44 min-w-32 text-xs whitespace-normal [overflow-wrap:anywhere]">
                      <Timestamp date={document.updatedAt} />
                      <div>
                        {document.updatedBy
                          ? `Changed by ${staffLabel(document.updatedBy)}`
                          : sourceLabel(document.createdBy)}
                      </div>
                    </TableCell>
                    {editable && (
                      <TableCell>
                        {!document.deleted && (
                          <DocumentActions
                            // A new document gets a fresh dialog state.
                            key={document.id}
                            productId={product.id}
                            document={document}
                            lastOn={document.enabled && onCount === 1}
                            onDone={onDone}
                          />
                        )}
                      </TableCell>
                    )}
                  </TableRow>
                );
              })
            )}
          </DataTable.Body>
        </DataTable>
      </div>
    </section>
  );
}

export function AIProductDetail(): JSX.Element {
  const { productId } = useParams({ from: "/ai-clients/products/$productId" });
  const product = useQuery(aiProductQuery(productId));
  // Outlives the buttons a write removes, such as Delete.
  // seq remounts the text, so a repeated notice is announced again.
  const [notice, setNotice] = useState<{
    id: string;
    text: string;
    seq: number;
  }>();
  // Where the keyboard lands when a write removes the control it came from.
  const heading = useRef<HTMLHeadingElement>(null);

  if (product.isPending) {
    return (
      <p role="status" className="text-muted-foreground text-sm">
        Loading AI product…
      </p>
    );
  }

  const retry = (
    <Button
      variant="outline"
      size="sm"
      disabled={product.isFetching}
      onClick={() => void product.refetch()}
    >
      Try again
    </Button>
  );

  // A failed refresh keeps the cached product, so an open edit keeps its draft.
  if (product.data === undefined) {
    // Only the server's own not-found answer means the ID is unknown; a 404
    // from anything in front of it is an ordinary failure.
    const missing =
      product.error instanceof ServiceError &&
      product.error.statusCode === 404 &&
      product.error.data$.name === "not_found";
    return (
      <div role="alert" className="space-y-3">
        <p className="text-sm">
          {missing
            ? "No AI product has this ID."
            : `Could not load this AI product. ${errorMessage(product.error)}`}
        </p>
        <div className="flex gap-2">
          {!missing && retry}
          <Button variant="ghost" size="sm" asChild>
            <Link to="/ai-clients/products" search={(previous) => previous}>
              Back to AI products
            </Link>
          </Button>
        </div>
      </div>
    );
  }

  const data = product.data;
  const onDone = (text: string): void => {
    const doneId = data.id;
    setNotice((previous) => ({
      id: doneId,
      text,
      seq: (previous?.seq ?? 0) + 1,
    }));
    // Staff may have moved to another product while it saved.
    setTimeout(() => {
      const target = heading.current;
      // A dialog that closed returns focus to its button when that remains.
      const lost =
        !document.activeElement || document.activeElement === document.body;
      if (lost && target?.isConnected && target.dataset.productId === doneId) {
        target.focus();
      }
    });
  };
  return (
    <div className="flex max-w-5xl flex-col gap-8">
      <div className="space-y-2">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <h1
              ref={heading}
              tabIndex={-1}
              data-product-id={data.id}
              className="min-w-0 text-xl font-semibold break-words outline-none"
            >
              {data.displayName}
            </h1>
            {data.deleted && (
              <Badge variant="outline" className={badgeTone.neutral}>
                Deleted
              </Badge>
            )}
          </div>
          <ProductActions
            // Another product gets fresh dialogs, so one open for this product
            // is never saved to another.
            key={data.id}
            product={data}
            onDone={onDone}
          />
        </div>
        {data.deleted && (
          <p className="text-muted-foreground text-sm">
            This AI product is deleted. Servers no longer recognize it on
            devices or at MCP sign-in. Organizations' saved blocks on it are
            kept. A block stops applying to a client_id that another AI
            product's CIMD then matches. Its CIMDs keep their saved status but
            are inactive at MCP sign-in. Restore it to change it again.
          </p>
        )}
        <div role="status" className="text-sm">
          {notice?.id === data.id && <p key={notice.seq}>{notice.text}</p>}
        </div>
        {product.error && (
          <div role="alert" className="flex flex-wrap items-center gap-2">
            <p className="text-sm">
              Could not refresh this AI product. It may be out of date.{" "}
              {errorMessage(product.error)}
            </p>
            {retry}
          </div>
        )}
      </div>
      <Overview product={data} />
      <Documents key={data.id} product={data} onDone={onDone} />
      <Signatures product={data} />
      <ClientNames product={data} />
    </div>
  );
}
