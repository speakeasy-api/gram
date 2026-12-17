import { useRoutes } from "@/routes";
import { Navigate, useParams } from "react-router";
import { skillVersionHref } from "./skill-version-href";

/**
 * Version links predate change requests: saved links and the regression
 * warning name a version under /versions. The Content tab shows any version
 * and offers Restore, so those links open the version there.
 */
export default function SkillVersionRedirect(): JSX.Element {
  const routes = useRoutes();
  const { skillId = "", versionId } = useParams<{
    skillId?: string;
    versionId?: string;
  }>();
  return (
    <Navigate
      replace
      to={skillVersionHref(
        routes.skills.detail.content.href(skillId),
        versionId,
      )}
    />
  );
}
