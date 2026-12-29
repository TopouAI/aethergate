import "server-only";

/** The API address as the Console server sees it. Browsers use /api/v1 on the Console itself. */
export const API_URL = (process.env.AETHERGATE_API_URL ?? "http://127.0.0.1:8080/api/v1").replace(/\/$/, "");
