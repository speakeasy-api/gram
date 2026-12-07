import { useSession } from "@/contexts/Auth";
import { useSdkClient } from "@/contexts/Sdk";
import { logoutToLogin } from "@/lib/logout-to-login";
import {
  authPageHref,
  safeSameOriginPath,
  safeSameOriginUrl,
} from "@/lib/safe-external-url";
import { AuthShell } from "./components/auth-shell";
import { RegisterPanel } from "./components/register-panel";
import { SignUpPanel } from "./components/signup-panel";
import { Navigate, useSearchParams } from "react-router";

export default function SignUp(): JSX.Element {
  const session = useSession();
  const client = useSdkClient();
  const [searchParams] = useSearchParams();
  const partnerCode = searchParams.get("partner_code") ?? "";
  const redirect = searchParams.get("redirect");
  const redirectTo = safeSameOriginUrl(redirect);

  if (session.session !== "" && session.activeOrganizationId !== "") {
    return <Navigate to={safeSameOriginPath(redirect) ?? "/"} replace />;
  }

  if (session.session === "") {
    return (
      <AuthShell page="Sign up" contentClassName="max-w-[400px] gap-5">
        <SignUpPanel redirectTo={redirectTo} partnerCode={partnerCode} />
      </AuthShell>
    );
  }

  // Signed in without an organization: the header offers Log out in place of
  // the page label, so the wrong account is not stuck here.
  return (
    <AuthShell
      contentClassName="max-w-[400px] gap-5"
      headerAction={
        <button
          type="button"
          onClick={() =>
            void logoutToLogin(
              client,
              // auth.login rejects codes over 80 code points; drop one
              // rather than strand the user on a failing Log in.
              authPageHref(
                "/login",
                redirect,
                partnerCode.trim().length > 80 ? "" : partnerCode,
              ),
            )
          }
          className="auth-mono text-[13px] leading-none text-(--muted) transition-colors hover:text-black"
        >
          Log out
        </button>
      }
    >
      <RegisterPanel redirectTo={redirectTo} partnerCode={partnerCode} />
    </AuthShell>
  );
}
