// 记忆库绑定管理面契约，逐字对齐 internal/admin/memory_bindings.go 与 docs/openapi.yaml。
// 列表包裹键为 items；/admin/keys 复用现有 keys 页面的 ["keys"] 缓存。

import { useQuery } from "@tanstack/react-query";

import type { ApiKey, ID } from "@/api/types";
import { api } from "@/lib/api";

/** 一条「API Key → MemoryCore 身份」绑定，字段与后端 DTO 一致。 */
export interface MemoryBinding {
  id: ID;
  api_key_id: ID;
  memory_user_id: string;
  team_id: string;
  agent_id: string;
  task_id: string;
  enabled: boolean;
  created_at: string;
  updated_at: string;
}

/** POST /admin/memory/bindings 的请求体；task_id 空串表示不设置。 */
export interface MemoryBindingInput {
  api_key_id: ID;
  memory_user_id: string;
  team_id: string;
  agent_id: string;
  task_id: string;
  enabled: boolean;
}

/** PUT /admin/memory/bindings/{id} 支持局部更新：编辑不改 API Key 时省略 api_key_id。 */
export type MemoryBindingUpdateInput = Omit<MemoryBindingInput, "api_key_id"> & {
  api_key_id?: ID;
};

export const memoryKeys = {
  all: ["memory-bindings"],
  keys: ["keys"],
};

export function useMemoryBindings() {
  return useQuery({
    queryKey: memoryKeys.all,
    queryFn: () => api<{ items: MemoryBinding[] }>("/admin/memory/bindings"),
  });
}

/** 密钥列表与现有 keys 页面共用同一缓存键，避免同一 /admin/keys 多份缓存。 */
export function useMemoryKeys() {
  return useQuery({
    queryKey: memoryKeys.keys,
    queryFn: () => api<{ keys: ApiKey[] }>("/admin/keys"),
  });
}

/** 写操作集中在此，页面统一用 useApiMutation 包一层失效与错误提示。 */
export const memoryApi = {
  create: (input: MemoryBindingInput) =>
    api<MemoryBinding>("/admin/memory/bindings", {
      method: "POST",
      body: JSON.stringify(input),
    }),
  update: (id: ID, input: MemoryBindingUpdateInput) =>
    api<MemoryBinding>("/admin/memory/bindings/" + id, {
      method: "PUT",
      body: JSON.stringify(input),
    }),
  remove: (id: ID) => api("/admin/memory/bindings/" + id, { method: "DELETE" }),
};