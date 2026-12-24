import { Navigate, Outlet } from "react-router-dom";

import { homePathForRole, useAuth } from "@/lib/auth";

/** RequireRole 按当前登录角色放行路由组；角色不符时回到该角色自己的工作区首页。 */
export function RequireRole({ role, to }: { role: "admin" | "user"; to?: string }) {
  const user = useAuth();
  if (user.role !== role) return <Navigate to={to ?? homePathForRole(user.role)} replace />;
  return <Outlet />;
}
