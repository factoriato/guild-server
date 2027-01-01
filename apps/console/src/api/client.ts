import createClient, { type Middleware } from "openapi-fetch";
import type { paths as SquirePaths } from "./squire.gen";
import type { paths as LanternPaths } from "./lantern.gen";
import type { paths as CrossroadsPaths } from "./crossroads.gen";

/** An API error with the envelope's stable code (TECH_SPEC §9). */
export class ApiError extends Error {
  constructor(
    public status: number,
    public code: string,
    message: string,
    public details?: Record<string, unknown>,
  ) {
    super(message);
  }
}

function cookie(name: string): string {
  const m = document.cookie.match(new RegExp("(?:^|; )" + name + "=([^;]*)"));
  return m ? decodeURIComponent(m[1]) : "";
}

// Mutations carry the CSRF token from the guild_csrf cookie (double submit).
const csrf: Middleware = {
  async onRequest({ request }) {
    if (request.method !== "GET" && request.method !== "HEAD") {
      request.headers.set("X-Guild-CSRF", cookie("guild_csrf"));
    }
    return request;
  },
};

const base = { baseUrl: "", credentials: "same-origin" as const };
export const squire = createClient<SquirePaths>(base);
export const lantern = createClient<LanternPaths>(base);
export const crossroads = createClient<CrossroadsPaths>(base);
for (const c of [squire, lantern, crossroads]) c.use(csrf);

type Result<T> = { data?: T; error?: unknown; response: Response };

/** Returns data or throws ApiError with the server's code and message. */
export async function unwrap<T>(p: Promise<Result<T>>): Promise<T> {
  const { data, error, response } = await p;
  if (response.ok) return data as T;
  const env = (error ?? {}) as { error?: { code?: string; message?: string; details?: Record<string, unknown> } };
  throw new ApiError(
    response.status,
    env.error?.code ?? "http_" + response.status,
    env.error?.message ?? `The server answered ${response.status}.`,
    env.error?.details,
  );
}

/** Makes sure the CSRF cookie exists before the first mutation. */
export async function primeCsrf() {
  if (!cookie("guild_csrf")) await fetch("/squire/api/setup", { credentials: "same-origin" });
}
