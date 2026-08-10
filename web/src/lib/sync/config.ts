/**
 * Resolves the WebSocket URL for the sync server's /ws endpoint.
 * Configurable via NEXT_PUBLIC_SYNC_SERVER_WS_URL for deployments where
 * the Go server isn't at the same host as the Next.js app (the common
 * case in local development: Next.js on :3000, the Go server on :8080).
 */
export function getSyncServerWsUrl(): string {
  const configured = process.env.NEXT_PUBLIC_SYNC_SERVER_WS_URL;
  if (configured) return configured;
  return "ws://localhost:8080/ws";
}
