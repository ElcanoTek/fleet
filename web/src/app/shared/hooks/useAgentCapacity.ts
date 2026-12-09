import { useSyncExternalStore } from "react";
import { cachedAgentCapacity, subscribeAgentCapacity, type AgentCapacity } from "@/app/shared/lib/agentCapacity";

// useAgentCapacity: the box's agent pool, live (shared/lib/agentCapacity).
// Every caller reads the same store and the same 15s poll, so the sidebar's
// indicator and the composer's warning always show the same reading. Null
// until the first reading arrives, and on a server that does not report it.

export function useAgentCapacity(): AgentCapacity | null {
  return useSyncExternalStore(subscribeAgentCapacity, cachedAgentCapacity);
}
