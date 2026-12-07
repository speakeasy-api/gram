import type { JSX, ReactNode } from "react";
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
        <Field label="Vendor">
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
          Deleting this product does not remove saved blocks.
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
          What Shadow AI looks for to find this product on a device.
        </p>
      </div>
      <dl className="divide-y">
        <Field label="App bundle IDs">
          <Values values={product.bundleIds} empty="None" />
        </Field>
        <Field label="Commands">
          <Values values={product.binaries} empty="None" />
        </Field>
        <Field label="Config folders">
          <Values values={product.configDirs} empty="None" />
        </Field>
        <Field label="Process names">
          <Values values={product.processNames} empty="None" />
        </Field>
        <Field label="Version key">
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
        <h2 className="text-base font-semibold">Reported names</h2>
        <p className="text-muted-foreground text-sm">
          Names the product sends when it connects to an MCP server. Any app can
          send any name, so these only label traffic. They never allow or block
          it.
        </p>
      </div>
      <Values values={product.clientInfoNames} empty="None" />
    </section>
  );
}

function Documents({ product }: { product: AdminAIProduct }): JSX.Element {
  return (
    <section className="grid gap-2">
      <div className="space-y-1">
        <h2 className="text-base font-semibold">Sign-in documents</h2>
        <p className="text-muted-foreground text-sm">
          Addresses that identify this product at sign-in. In a pattern, each *
          matches one part of the path.
        </p>
        <details className="text-muted-foreground text-sm">
          <summary className="cursor-pointer">About status and checks</summary>
          <p className="mt-2">
            Off documents are kept but no longer admit the product from the
            catalog. An issuer that accepts any client, or lists the address
            itself, can still admit it. Check shows whether Speakeasy fetched
            the live document.
          </p>
        </details>
      </div>
      <div className="overflow-x-auto rounded-lg border">
        <DataTable cellPadding="condensed">
          <TableHeader className="bg-muted">
            <TableRow>
              <TableHead scope="col">Document</TableHead>
              <TableHead scope="col">Address</TableHead>
              <TableHead scope="col">Status</TableHead>
              <TableHead scope="col">Check</TableHead>
              <TableHead scope="col">Last changed</TableHead>
            </TableRow>
          </TableHeader>
          <DataTable.Body>
            {product.documents.length === 0 ? (
              <DataTable.NoResultsMessage className="text-muted-foreground">
                This product has no documents.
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
                      <div className="w-48 max-w-full sm:w-72 lg:w-[26rem]">
                        <CopyValue
                          label={`address of ${document.displayName}`}
                          value={document.url}
                          className="break-all whitespace-normal!"
                        />
                        <p className="text-muted-foreground text-xs">
                          {document.isPattern ? "Pattern" : "Exact address"}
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
                    <TableCell className="text-muted-foreground text-xs">
                      <Timestamp date={document.updatedAt} />
                      <div>
                        {document.updatedBy
                          ? `Changed by ${staffLabel(document.updatedBy)}`
                          : sourceLabel(document.createdBy)}
                      </div>
                    </TableCell>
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

  if (product.isPending) {
    return (
      <p role="status" className="text-muted-foreground text-sm">
        Loading product…
      </p>
    );
  }

  if (product.error) {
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
            ? "No product has this ID."
            : `Could not load this product. ${errorMessage(product.error)}`}
        </p>
        <div className="flex gap-2">
          {!missing && (
            <Button
              variant="outline"
              size="sm"
              disabled={product.isFetching}
              onClick={() => void product.refetch()}
            >
              Try again
            </Button>
          )}
          <Button variant="ghost" size="sm" asChild>
            <Link to="/ai-clients/products" search={(previous) => previous}>
              Back to products
            </Link>
          </Button>
        </div>
      </div>
    );
  }

  const data = product.data;
  return (
    <div className="flex max-w-5xl flex-col gap-8">
      <div className="space-y-1">
        <div className="flex flex-wrap items-center gap-2">
          <h1 className="text-xl font-semibold break-words">
            {data.displayName}
          </h1>
          {data.deleted && (
            <Badge variant="outline" className={badgeTone.neutral}>
              Deleted
            </Badge>
          )}
        </div>
        {data.deleted && (
          <p className="text-muted-foreground text-sm">
            This product is marked deleted in the catalog. Servers stop
            recognizing it on devices and at sign-in after they load a valid
            catalog update.
          </p>
        )}
      </div>
      <Overview product={data} />
      <Documents product={data} />
      <Signatures product={data} />
      <ClientNames product={data} />
    </div>
  );
}
