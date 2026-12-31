import type { AgentIdentifyRule } from "@/api/types";

export function suggestedAgentNames(rules: AgentIdentifyRule[]): string[] {
  const names = new Set<string>();
  for (const rule of rules) {
    const name = (rule.name ?? "").trim().toLowerCase();
    if (name) names.add(name);
  }
  return Array.from(names).sort();
}
