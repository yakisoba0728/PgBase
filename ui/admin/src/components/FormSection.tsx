import { FormSection as StratumSection } from "@yakihyuk0728/stratum-ui";
import type { ReactNode } from "react";

export function FormSection({ title, hint, children }: { title: string; hint?: ReactNode; children: ReactNode }) {
  return <StratumSection title={title} description={hint}>{children}</StratumSection>;
}
