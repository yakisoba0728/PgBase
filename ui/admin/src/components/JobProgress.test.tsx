import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { JobProgress } from "./JobProgress";

describe("measured job progress", () => {
  it.each([
    [2, 3, 2, "66%"],
    [7, 5, 5, "100%"],
    [-1, 5, 0, "0%"],
  ] as const)("displays the same bounded fraction that it announces (%s of %s)", (done, total, value, percent) => {
    render(<JobProgress title="Export" state="running" detail="Reading records" done={done} total={total} />);
    const progress = screen.getByRole("progressbar", { name: "Export" });
    expect(progress).toHaveAttribute("aria-valuenow", String(value));
    expect(progress).toHaveAttribute("aria-valuemax", String(total));
    expect(screen.getByText(percent)).toBeVisible();
  });

  it.each([[undefined, 5], [1, 0], [1, Infinity], [NaN, 5]])("omits unknown progress (%s of %s)", (done, total) => {
    render(<JobProgress title="Export" state="running" detail="Reading records" done={done} total={total} />);
    expect(screen.getByRole("region", { name: "Export" })).toHaveTextContent("Reading records");
    expect(screen.queryByRole("progressbar")).toBeNull();
    expect(screen.queryByText(/%/)).toBeNull();
  });
});
