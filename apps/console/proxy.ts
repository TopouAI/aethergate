import { NextResponse, type NextRequest } from "next/server";

import { API_URL } from "@/lib/api-url";

/**
 * Forwards browser calls to the API. Everything stays on one origin, so the
 * session cookie is first-party and the API needs no CORS.
 */
export function proxy(request: NextRequest) {
  const { pathname, search } = request.nextUrl;
  const headers = new Headers(request.headers);
  // People sign in with the cookie, and AI tools have their own credentials.
  // The service token works only for scripts next to the API.
  if (!/^bearer ag_agent_/i.test(headers.get("authorization") ?? "")) headers.delete("authorization");
  headers.delete("x-aethergate-actor");
  return NextResponse.rewrite(new URL(`${API_URL}${pathname.slice("/api/v1".length)}${search}`), { request: { headers } });
}

export const config = { matcher: "/api/v1/:path*" };
