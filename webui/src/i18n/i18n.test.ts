import { afterEach, describe, expect, it, vi } from "vitest";

import { en } from "./en";
import { translate } from "./index";
import { zhCN } from "./zh-CN";

describe("i18n", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.resetModules();
  });

  it("keeps english and chinese key sets identical", () => {
    expect(Object.keys(zhCN).sort()).toEqual(Object.keys(en).sort());
  });

  it("exposes rate-limit labels in both languages", () => {
    for (const key of ["key.rpm", "key.tpm", "key.modelRateLimits", "key.addModelLimit",
                       "key.selectModel", "model.rpm", "model.tpm", "model.rpmHint"]) {
      expect(en[key as keyof typeof en]).toBeTruthy();
      expect(zhCN[key as keyof typeof zhCN]).toBeTruthy();
    }
  });

  it("exposes realtime protocol and model-type labels in both languages", () => {
    for (const key of [
      "provider.protocol.geminiGenerateContent",
      "provider.protocol.openaiDecisions",
      "provider.protocol.systemone",
      "provider.protocol.openaiEmbeddings",
      "provider.protocol.openaiImages",
      "provider.protocol.cohereRerank",
      "provider.protocol.openaiRealtime",
      "provider.protocol.geminiLive",
      "provider.mode.realtime",
    ]) {
      expect(en[key as keyof typeof en]).toBeTruthy();
      expect(zhCN[key as keyof typeof zhCN]).toBeTruthy();
    }
    expect(translate("en", "provider.protocol.openaiRealtime")).toBe("OpenAI Realtime");
    expect(translate("en", "provider.protocol.geminiLive")).toBe("Gemini Live");
    expect(translate("en", "provider.mode.realtime")).toBe("Realtime");
    expect(translate("zh-CN", "provider.mode.realtime")).toBe("实时语音");
  });

  it("exposes usage dashboard labels in both languages", () => {
    for (const key of [
      "usage.tab.overview",
      "usage.tab.models",
      "usage.tab.keys",
      "usage.tab.users",
      "usage.tab.groups",
      "usage.tab.endpoints",
      "usage.tab.logs",
      "usage.tab.sessions",
      "usage.sessionsNote",
      "usage.sessionsFiltered",
      "usage.sessionsEmpty",
      "usage.sessionsEmptyHint",
      "usage.viewTurns",
      "usage.session.id",
      "usage.session.recent",
      "usage.session.turnCount",
      "usage.session.turns",
      "usage.metric.successRate",
      "usage.metric.avgLatency",
      "usage.metric.cacheReadRatio",
      "usage.metric.share",
      "usage.activeModels",
      "usage.activeKeys",
      "usage.coverage",
      "usage.readOnlyRange",
      "usage.expand",
    ]) {
      expect(en[key as keyof typeof en]).toBeTruthy();
      expect(zhCN[key as keyof typeof zhCN]).toBeTruthy();
    }
  });

  it("exposes memory library labels in both languages", () => {
    for (const key of [
      "nav.memory",
      "memory.title",
      "memory.hint",
      "memory.new",
      "memory.edit",
      "memory.apiKey",
      "memory.apiKeyHint",
      "memory.apiKeyPlaceholder",
      "memory.apiKeyRequired",
      "memory.memoryUserId",
      "memory.memoryUserIdHint",
      "memory.teamId",
      "memory.teamIdHint",
      "memory.agentId",
      "memory.agentIdHint",
      "memory.taskId",
      "memory.taskIdHint",
      "memory.enabledHint",
      "memory.noKeys",
      "memory.emptyTitle",
      "memory.emptyHint",
      "memory.guide.repoLink",
      "memory.guide.installTitle",
      "memory.guide.installBody",
      "memory.guide.coreTitle",
      "memory.guide.coreIntro",
      "memory.guide.coreHostDesc",
      "memory.guide.coreApiKeyDesc",
      "memory.guide.coreSkillDesc",
      "memory.guide.coreStrictDesc",
      "memory.guide.coreLlmDesc",
      "memory.guide.aigateTitle",
      "memory.guide.aigateCredential",
      "memory.guide.aigateConfig",
      "memory.guide.aigateEndpoint",
      "memory.guide.aigateCredentialId",
      "memory.guide.aigateService",
      "memory.guide.aigateOptional",
      "memory.guide.aigateStart",
      "memory.guide.aigatePrivate",
      "memory.guide.identitiesTitle",
      "memory.guide.identitiesBody",
      "memory.guide.bindingTitle",
      "memory.guide.bindingIntro",
      "memory.guide.bindingRules",
      "memory.guide.bindingDone",
      "memory.deleteConfirm",
      "memory.updatedAt",
    ]) {
      expect(en[key as keyof typeof en]).toBeTruthy();
      expect(zhCN[key as keyof typeof zhCN]).toBeTruthy();
    }
    expect(translate("zh-CN", "nav.memory")).toBe("记忆库");
    expect(translate("en", "nav.memory")).toBe("Memory library");
    expect(translate("en", "memory.apiKeyPlaceholder")).toBe("Select an API key");
    expect(translate("en", "memory.apiKeyRequired")).toBe("API key is required");
  });

  it("translates by language", () => {
    expect(translate("en", "nav.dashboard")).toBe("Overview");
    expect(translate("zh-CN", "nav.dashboard")).toBe("总览");
  });

  it("exposes project admin labels in both languages", () => {
    for (const key of [
      "nav.myProjects",
      "user.role.project_admin",
      "project.adminsButton",
      "project.adminsTitle",
      "project.adminsHint",
      "project.adminsEmpty",
      "myProjects.emptyTitle",
      "myProject.notFound",
      "myProject.notFoundHint",
      "myProject.back",
      "myProject.readonlyHint",
      "myProject.infoTitle",
    ]) {
      expect(en[key as keyof typeof en]).toBeTruthy();
      expect(zhCN[key as keyof typeof zhCN]).toBeTruthy();
    }
  });

  it("interpolates named placeholders", () => {
    expect(translate("en", "app.name", { name: "x" })).toBe("AIGate Console");
  });

  it("exposes the personal dashboard navigation labels in both languages", () => {
    for (const key of ["nav.myDashboard", "nav.myGroup"]) {
      expect(translate("en", key as keyof typeof en)).toBeTruthy();
      expect(translate("zh-CN", key as keyof typeof zhCN)).toBeTruthy();
    }
    expect(translate("en", "nav.myDashboard")).toBe("Overview");
    expect(translate("zh-CN", "nav.myDashboard")).toBe("概览");
  });

  it("falls back to the default when localStorage is unavailable", async () => {
    vi.stubGlobal("localStorage", {
      getItem: () => {
        throw new Error("SecurityError");
      },
      setItem: () => {
        throw new Error("QuotaExceededError");
      },
    });
    vi.resetModules();

    const fresh = await import("./index");
    expect(fresh.getLangPref()).toBe("system");
    expect(() => fresh.setLang("en")).not.toThrow();
    expect(fresh.getLangPref()).toBe("en");
    expect(fresh.translate("en", "nav.dashboard")).toBe("Overview");
  });
});
