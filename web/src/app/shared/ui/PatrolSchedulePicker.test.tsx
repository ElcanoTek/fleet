import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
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

  // A label around a whole row also labelled the mode button in it: the
  // button was named "Repeat Weekdays (Mon–Fri)" and a click on the word
  // "Repeat" pressed it. Each word now labels its own field only.
  it("names each mode button by its own words, and each label points at its field", () => {
    render(<Harness cron="0 9 * * 1-5" timezone="UTC" />);
    const repeat = screen.getByTestId("pick-frequency");
    const zone = screen.getByTestId("pick-timezone");
    expect(screen.getByRole("combobox", { name: "Repeat" })).toBe(repeat);
    expect(screen.getByRole("combobox", { name: "Time zone" })).toBe(zone);
    expect(screen.getByRole("button", { name: "Advanced cron" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Custom zone" })).toBeTruthy();

    // A click on a word reaches the field it names and changes no mode.
    const repeatWord = screen.getByText("Repeat");
    expect((repeatWord as HTMLLabelElement).control).toBe(repeat);
    fireEvent.click(repeatWord);
    expect(screen.queryByTestId("pick-raw-cron")).toBeNull();
    expect((repeat as HTMLSelectElement).value).toBe("weekdays");
    const zoneWord = screen.getByText("Time zone");
    expect((zoneWord as HTMLLabelElement).control).toBe(zone);
    fireEvent.click(zoneWord);
    expect(screen.queryByTestId("pick-timezone-custom")).toBeNull();

    // The other side of each mode: the buttons keep their own names, and the
    // word follows the field that replaced the select.
    fireEvent.click(screen.getByRole("button", { name: "Custom zone" }));
    expect(screen.getByRole("textbox", { name: "Time zone" })).toBe(screen.getByTestId("pick-timezone-custom"));
    expect(screen.getByRole("button", { name: "Pick from list" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Advanced cron" }));
    expect(screen.getByRole("textbox", { name: "Cron expression (5 fields: min hour day month weekday)" })).toBe(
      screen.getByTestId("pick-raw-cron"),
    );
    expect(screen.getByRole("button", { name: "Use simple schedule" })).toBeTruthy();
    expect(screen.getByRole("combobox", { name: "Repeat" })).toBe(screen.getByTestId("pick-frequency"));
  });

  // WCAG 2.5.3: the name of a day button holds the text on it ("Mon", not
  // "Monday"), so speech input finds it; the full name is its description.
  // The group is named by its visible caption.
  it("names a day button by the text it shows and says whether it is on", () => {
    render(<Harness cron="0 9 * * 1,3,5" timezone="UTC" />);
    const days = screen.getByRole("group", { name: "On days" });
    const mon = within(days).getByRole("button", { name: "Mon" });
    expect(mon).toHaveAccessibleDescription("Monday");
    expect(mon.getAttribute("aria-pressed")).toBe("true");
    const tue = within(days).getByRole("button", { name: "Tue" });
    expect(tue.getAttribute("aria-pressed")).toBe("false");
    fireEvent.click(tue);
    expect(within(days).getByRole("button", { name: "Tue" }).getAttribute("aria-pressed")).toBe("true");
    for (const button of within(days).getAllByRole("button")) {
      expect(button.textContent).not.toBe("");
      expect(button).toHaveAccessibleName(button.textContent ?? "");
    }
  });

  // The last day on cannot be turned off. It used to look pressable and do
  // nothing; it is aria-disabled now (still focusable, so a keyboard or
  // screen reader user reaches it) and its description says why.
  it("says why the only day on cannot be turned off, and keeps it reachable", () => {
    render(<Harness cron="0 9 * * 1,3" timezone="UTC" />);
    const days = screen.getByRole("group", { name: "On days" });
    const mon = within(days).getByRole("button", { name: "Mon" });
    expect(mon.getAttribute("aria-disabled")).toBeNull();
    fireEvent.click(within(days).getByRole("button", { name: "Wed" }));
    expect(mon.getAttribute("aria-pressed")).toBe("true");
    expect(mon.getAttribute("aria-disabled")).toBe("true");
    expect(mon).toHaveAccessibleDescription("Monday. At least one day is needed.");
    expect((mon as HTMLButtonElement).disabled).toBe(false);
    mon.focus();
    expect(document.activeElement).toBe(mon);
    // A second day on makes it an ordinary toggle again.
    fireEvent.click(within(days).getByRole("button", { name: "Fri" }));
    expect(mon.getAttribute("aria-disabled")).toBeNull();
    expect(mon).toHaveAccessibleDescription("Monday");
  });

  // Pressing it changes nothing, so a host never marks its schedule edited.
  it("sends no change when the only day on is pressed", () => {
    const onChangeCron = vi.fn();
    render(<PatrolSchedulePicker cron="0 9 * * 1" timezone="UTC" onChangeCron={onChangeCron} testIdPrefix="pick" />);
    fireEvent.click(screen.getByText("Mon"));
    expect(onChangeCron).not.toHaveBeenCalled();
    fireEvent.click(screen.getByText("Tue"));
    expect(onChangeCron).toHaveBeenCalledWith("0 9 * * 1,2");
  });

  it("shows a valid schedule it has no words for as written", () => {
    render(<Harness cron="@daily" timezone="UTC" />);
    expect(screen.queryByTestId("pick-problem")).toBeNull();
    expect(screen.getByTestId("pick").textContent).toContain("Schedule: @daily · UTC");
  });

  // QA #2102: "At 09:00 (Europe/Prague (GMT+1))". A zone's label carries its
  // own parentheses, so the schedule line does not wrap it in a second pair.
  it("names the zone after the schedule without nesting parentheses", () => {
    render(<Harness cron="0 9 * * *" timezone="Europe/Prague" />);
    const text = screen.getByTestId("pick").textContent ?? "";
    expect(text).toMatch(/Schedule: At 09:00 · Europe\/Prague \([^()]+\)/);
    expect(text).not.toMatch(/\([^)]*\(/);
  });
});
