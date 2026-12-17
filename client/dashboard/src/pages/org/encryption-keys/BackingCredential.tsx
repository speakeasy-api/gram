import { InfoField, InfoText } from "@/components/detail-fields";
import { Skeleton } from "@/components/ui/Skeleton";
import { useOrgRoutes } from "@/routes";
import { useGetGcpIamCredential } from "@gram/client/react-query/getGcpIamCredential";
import { GramError } from "@gram/client/models/errors/gramerror.js";
import { Link } from "react-router";

// BackingCredential links to the credential that reaches this key. It resolves
// the name rather than showing the id, and stays useful when the credential has
// been deleted out from under the key — a state older rows can still be in, and
// the one thing that most needs explaining when verify starts failing.
export function BackingCredential({
  credentialId,
  missingMessage,
}: {
  credentialId: string;
  // What a reader should know when the credential is gone, which depends on
  // what the key is for.
  missingMessage: string;
}): JSX.Element {
  const orgRoutes = useOrgRoutes();
  const {
    data: credential,
    isLoading,
    isError,
    error,
  } = useGetGcpIamCredential({ id: credentialId }, undefined, {
    throwOnError: false,
  });
  // A missing or deleted credential reads back as not found; that is the
  // deleted case below, not a lookup failure.
  const deleted = error instanceof GramError && error.statusCode === 404;

  if (isLoading) {
    return (
      <InfoField label="External credential">
        <Skeleton label="Loading external credential" className="h-5 w-48" />
      </InfoField>
    );
  }

  // A lookup that failed says nothing about whether the credential exists, so it
  // must not be reported as deleted: an operator told the credential is gone
  // goes looking for a cause that is not there.
  if (isError && !deleted) {
    return (
      <InfoField label="External credential">
        <InfoText>Could not load this key's credential.</InfoText>
      </InfoField>
    );
  }

  // A credential the key names but that reads back absent is the deleted case,
  // which verify reports as credential_deleted. Say so here rather than
  // rendering a link to a page that will bounce.
  if (!credential) {
    return (
      <InfoField label="External credential">
        <InfoText>{missingMessage}</InfoText>
      </InfoField>
    );
  }

  return (
    <InfoField label="External credential">
      <Link
        to={orgRoutes.externalServices.credentialDetail.href(
          "gcp",
          credentialId,
        )}
        className="underline underline-offset-2"
      >
        <InfoText>{credential.name}</InfoText>
      </Link>
    </InfoField>
  );
}
