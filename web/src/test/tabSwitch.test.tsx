// The tab-switch check, checked: it passes a panel that keeps its choice in
// page memory, and fails one that keeps it in component state, which is the
// bug it exists to catch (#2105 QA).

import { afterEach, describe, expect, it } from "vitest";
import { cleanup, render } from "@testing-library/react";
import { useState } from "react";

import { PageMemoryProvider, usePageMemory } from "@/app/shared/hooks/usePageMemory";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";

import { expectKeptAcrossTabSwitch } from "./tabSwitch";

afterEach(cleanup);

function KeptPanel() {
  const [days, setDays] = usePageMemory<string>("days", "7");
  return (
    <label>
      Window
      <select value={days} onChange={(e) => setDays(e.target.value)}>
        <option value="7">7 days</option>
        <option value="30">30 days</option>
      </select>
    </label>
  );
}

function ForgetfulPanel() {
  const [days, setDays] = useState("7");
  return (
    <label>
      Window
      <select value={days} onChange={(e) => setDays(e.target.value)}>
        <option value="7">7 days</option>
        <option value="30">30 days</option>
      </select>
    </label>
  );
}

function Page({ panel }: { panel: React.ReactNode }) {
  return (
    <PageMemoryProvider>
      <Tabs defaultValue="one">
        <TabsList>
          <TabsTrigger value="one">One</TabsTrigger>
          <TabsTrigger value="two">Two</TabsTrigger>
        </TabsList>
        <TabsContent value="one">{panel}</TabsContent>
        <TabsContent value="two">
          <p>Something else</p>
        </TabsContent>
      </Tabs>
    </PageMemoryProvider>
  );
}

const check = () =>
  expectKeptAcrossTabSwitch({ tab: "One", away: ["Two"], controls: [{ label: "Window", value: "30" }] });

describe("expectKeptAcrossTabSwitch", () => {
  it("passes a panel that keeps its choice in page memory", async () => {
    render(<Page panel={<KeptPanel />} />);
    await check();
  });

  it("fails a panel that keeps its choice in component state", async () => {
    render(<Page panel={<ForgetfulPanel />} />);
    await expect(check()).rejects.toThrow(/Window after a visit to Two/);
  });

  it("fails a control that cannot take the value it is given", async () => {
    render(<KeptPanel />);
    await expect(
      expectKeptAcrossTabSwitch({ tab: /./, away: [], controls: [{ label: "Window", value: "45" }] }),
    ).rejects.toThrow(/Window took the value/);
  });
});
