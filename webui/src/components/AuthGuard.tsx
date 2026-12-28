import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { Navigate, Outlet, useLocation, useNavigate } from "react-router-dom";

import { MeContext } from "@/components/MeContext";
import { RouteFallback } from "@/components/RouteFallback";
import { UNAUTHORIZED_EVENT, api } from "@/lib/api";
import { AuthContext, type AuthUser } from "@/lib/auth";
import { clearCSRFToken, setCSRFToken } from "@/lib/session";

type MeResponse = AuthUser & { csrf_token?: string };

// AuthGuard 调用 /api/user/me 确认登录态，把身份与 CSRF token 交给路由组，并接管任意请求返回的 401。
export function AuthGuard() {
  const location = useLocation();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [user, setUser] = useState<AuthUser | null>(null);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    const onUnauthorized = () => {
      // 401 意味着会话/token 已换或失效，先清掉上一身份的查询缓存再回登录页。
      queryClient.clear();
      navigate("/login", { replace: true });
    };
    window.addEventListener(UNAUTHORIZED_EVENT, onUnauthorized);
    return () => window.removeEventListener(UNAUTHORIZED_EVENT, onUnauthorized);
  }, [navigate, queryClient]);

  useEffect(() => {
    // AuthGuard 每次挂载都重新请求 /api/user/me；SPA 登录不刷新页面，
    // 挂载即为身份切换锚点，先清除上一身份留下的详情/部门/配额/用量缓存。
    queryClient.clear();
    let active = true;
    api<MeResponse>("/api/user/me")
      .then((me) => {
        if (!active) return;
        if (me.csrf_token) setCSRFToken(me.csrf_token);
        else clearCSRFToken();
        setUser({
          id: me.id,
          username: me.username,
          display_name: me.display_name,
          email: me.email,
          role: me.role,
          group_id: me.group_id,
          group_name: me.group_name,
          quota_unit: me.quota_unit,
        });
      })
      .catch(() => {
        if (!active) return;
        setFailed(true);
      });
    return () => {
      active = false;
    };
  }, [queryClient]);

  if (failed) return <Navigate to="/login" replace state={{ from: location }} />;
  if (!user) return <RouteFallback />;
  return (
    <AuthContext.Provider value={user}>
      <MeContext.Provider value={user}>
        <Outlet />
      </MeContext.Provider>
    </AuthContext.Provider>
  );
}
