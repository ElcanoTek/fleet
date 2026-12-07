import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";
import { afterEach, describe, expect, it } from "vitest";
import { PatrolSchedulePicker } from "./PatrolSchedulePicker";

afterEach(cleanup);

function Harness({ cron: initialCron, timezone: initialZone }: { cron: string; timezone: string }) {
  const [cron, setCron] = useState(initialCron);
  const [timezone, setTimezone] = useState(initialZone);
  return (
    <PatrolSchedulePicker
      cron={cron}
      timezone={timezone}
      onChangeCron={setCron}
      onChangeTimezone={setTimezone}
      testIdPrefix="pick"
      problemId="pick-problem-line"
    />
  );
}

describe("PatrolSchedulePicker", () => {
  it("names an out-of-range field instead of describing it as a schedule", () => {
    render(<Harness cron="61 * * * *" timezone="UTC" />);
    const problem = screen.getByTestId("pick-problem");
    expect(problem.textContent).toBe("The minute field allows 0–59; 61 is out of range.");
    expect(problem.id).toBe("pick-problem-line");
    expect(screen.queryByText(/At minute 61/)).toBeNull();
    const input = screen.getByTestId("pick-raw-cron");
    expect(input.getAttribute("aria-invalid")).toBe("true");
    expect(input.getAttribute("aria-describedby")).toBe("pick-problem-line");

    fireEvent.change(input, { target: { value: "*/2 * * * *" } });
    expect(screen.getByTestId("pick-problem").textContent).toContain("at most once every 5 minutes");

    fireEvent.change(input, { target: { value: "*/5 * * * *" } });
    expect(screen.queryByTestId("pick-problem")).toBeNull();
    expect(input.getAttribute("aria-invalid")).toBeNull();
    expect(screen.getByText(/Every 5 minutes/)).toBeTruthy();
  });

  it("names a custom zone the server does not know", () => {
    render(<Harness cron="0 9 * * 1-5" timezone="UTC" />);
    fireEvent.click(screen.getByText("Custom zone"));
    const zone = screen.getByTestId("pick-timezone-custom");
    fireEvent.change(zone, { target: { value: "Mars/Olympus" } });
    expect(screen.getByTestId("pick-problem").textContent).toContain("“Mars/Olympus”");
    expect(zone.getAttribute("aria-invalid")).toBe("true");
    fireEvent.change(zone, { target: { value: "Europe/Madrid" } });
    expect(screen.queryByTestId("pick-problem")).toBeNull();
  });

  // The region is there before the problem, or a screen reader would not
  // announce it.
  it("announces a problem in a polite live region that is already present", () => {
    render(<Harness cron="61 * * * *" timezone="UTC" />);
    const input = screen.getByTestId("pick-raw-cron");
    fireEvent.change(input, { target: { value: "*/5 * * * *" } });
    const region = screen.getByTestId("pick").querySelector('[aria-live="polite"]');
    expect(region?.textContent).toBe("");
    fireEvent.change(input, { target: { value: "*/2 * * * *" } });
    expect(screen.getByTestId("pick").querySelector('[aria-live="polite"]')).toBe(region);
    expect(region?.textContent).toContain("at most once every 5 minutes");
  });

  it("takes the caller's verdict when it passes one", () => {
    render(
      <PatrolSchedulePicker
        cron="*/2 * * * *"
        timezone="UTC"
        onChangeCron={() => {}}
        testIdPrefix="pick"
        problem={null}
      />,
    );
    expect(screen.queryByTestId("pick-problem")).toBeNull();
    expect(screen.getByTestId("pick").textContent).toContain("Schedule:");
  });

  it("shows a valid schedule it has no words for as written", () => {
    render(<Harness cron="@daily" timezone="UTC" />);
    expect(screen.queryByTestId("pick-problem")).toBeNull();
    expect(screen.getByTestId("pick").textContent).toContain("Schedule: @daily (UTC)");
  });
});
