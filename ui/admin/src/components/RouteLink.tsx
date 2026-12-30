import type { RenderLink } from "@yakihyuk0728/stratum-ui";
import { Link } from "react-router";

// Stratum supplies app-relative destinations. React Router adds the configured
// admin basename and owns navigation, blockers, modified clicks and history.
export const renderRouteLink: RenderLink = ({ href, ...props }) => <Link {...props} to={href} />;
