import http from "node:http";
import { parseEnv } from "@neon/env";
import { createRealtime, rawSql } from "@neon/realtime/server";
import neonConfig from "../../neon.js";

interface BoundaryExportRow {
  id: number;
  scope: string;
  object_key: string;
  content_type: string;
  size_bytes: number;
  created_at: Date;
}

const env = parseEnv(neonConfig, [
  "DATABASE_URL",
  "NEON_REALTIME_URL",
  "NEON_REALTIME_SECRET",
]);

function extractDbName(databaseUrl: string): string {
  try {
    const parsed = new URL(databaseUrl);
    const name = parsed.pathname.replace(/^\//, "");
    return name || "neondb";
  } catch {
    return "neondb";
  }
}

const dbName = extractDbName(env.postgres.databaseUrl);
const realtime = createRealtime({
  secret: env.realtime.secret,
  db: dbName,
  debugMode: process.env.ENVIRONMENT !== "production",
});

const exportsQuery = rawSql<BoundaryExportRow>(
  `SELECT id, scope, object_key, content_type, size_bytes, created_at
   FROM boundary_exports
   ORDER BY created_at DESC
   LIMIT 20`
);

const port = Number(process.env.REALTIME_SIGNER_PORT || "18081");

const server = http.createServer(async (req, res) => {
  if (req.method === "GET" && req.url === "/health") {
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(JSON.stringify({ ok: true, db: dbName }));
    return;
  }

  if (req.method === "POST" && req.url === "/seal/exports") {
    try {
      const sealedQuery = await realtime.seal({ query: exportsQuery });
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(
        JSON.stringify({
          sealedQuery,
          realtimeUrl: env.realtime.url,
        })
      );
    } catch (err) {
      const message = err instanceof Error ? err.message : "Failed to seal query";
      res.writeHead(500, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ error: message }));
    }
    return;
  }

  res.writeHead(404, { "Content-Type": "application/json" });
  res.end(JSON.stringify({ error: "not found" }));
});

server.listen(port, "127.0.0.1", () => {
  console.log(`Neon Realtime signer listening on 127.0.0.1:${port} (db=${dbName})`);
});

function shutdown() {
  server.close(() => process.exit(0));
  server.closeAllConnections?.();
  setTimeout(() => process.exit(0), 1000).unref();
}

process.on("SIGTERM", shutdown);
process.on("SIGINT", shutdown);
