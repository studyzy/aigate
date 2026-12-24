import { useEffect } from "react";
import { Navigate, Outlet, useLocation, useNavigate } from "react-router-dom";

import { useMeQuery } from "@/components/MeContext";
import { RouteFallback } from "@/components/RouteFallback";
import { canAccessPath, isConsoleRole } from "@/components/sidebarNav";
import { UNAUTHORIZED_EVENT } from "@/lib/api";
import { clearToken, getToken } from "@/lib/session";

// AuthGuard 拦住未登录访问，接管任意请求返回的 401，并按角色限制可进入的路由。
export function AuthGuard() {
  const token = getToken();
  const location = useLocation();
  const navigate = useNavigate();
  const meQuery = useMeQuery(!!token);
  const me = meQuery.data;
  const forbidden = !!me && !isConsoleRole(me.role);

  useEffect(() => {
    const onUnauthorized = () => navigate("/login", { replace: true });
    window.addEventListener(UNAUTHORIZED_EVENT, onUnauthorized);
    return () => window.removeEventListener(UNAUTHORIZED_EVENT, onUnauthorized);
  }, [navigate]);

  useEffect(() => {
    if (!forbidden) return;
    clearToken();
    navigate("/login", { replace: true });
  }, [forbidden, navigate]);

  if (!token) return <Navigate to="/login" replace state={{ from: location }} />;
  if (forbidden) return <RouteFallback />;
  if (!me) return meQuery.isError ? <Navigate to="/login" replace /> : <RouteFallback />;
  if (!canAccessPath(me.role, location.pathname)) return <Navigate to="/groups" replace />;
  return <Outlet />;
}
