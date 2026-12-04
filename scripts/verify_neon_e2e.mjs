import { spawn } from "node:child_process";
import assert from "node:assert/strict";
import { pathToFileURL } from "node:url";
import path from "node:path";

const cwd = process.cwd();
const { createRealtimeClient } = await import(
  pathToFileURL(path.join(cwd, "node_modules/@neon/realtime/dist/client.js")).href
);

const PORT = "18085";
const BASE_URL = `http://127.0.0.1:${PORT}`;

const appProc = spawn("./bin/api", [], {
  cwd,
  env: { ...process.env, PORT },
  stdio: ["ignore", "pipe", "pipe"],
});

const logs = [];
appProc.stdout.on("data", (d) => logs.push(d.toString()));
appProc.stderr.on("data", (d) => logs.push(d.toString()));

async function waitForHealth() {
  for (let i = 0; i < 40; i++) {
    try {
      const res = await fetch(`${BASE_URL}/health`);
      if (res.ok) return await res.json();
    } catch {
      // retry
    }
    await new Promise((r) => setTimeout(r, 250));
  }
  throw new Error(`App did not become healthy in time.\nLogs:\n${logs.join("")}`);
}

let client;
let sub;
let createdId;

try {
  const health = await waitForHealth();
  console.log("1. App Health:", JSON.stringify(health));

  // Verify SPA HTML routes
  const homeRes = await fetch(`${BASE_URL}/`);
  assert.equal(homeRes.status, 200);
  const homeHtml = await homeRes.text();
  assert.ok(homeHtml.includes("<title>"), "Expected SPA index.html");
  console.log("2. Frontend SPA (/):", homeRes.status, "HTML bytes:", homeHtml.length);

  // Verify Lakebase Postgres (pooled DATABASE_URL)
  const countiesRes = await fetch(`${BASE_URL}/api/v1/counties`);
  assert.equal(countiesRes.status, 200);
  const countiesJson = await countiesRes.json();
  assert.equal(countiesJson.features?.length, 47);
  console.log("3a. Lakebase Postgres GET /api/v1/counties:", countiesRes.status, "features:", countiesJson.features.length);

  const spatialRes = await fetch(`${BASE_URL}/api/v1/spatial/intersect`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ latitude: -1.286389, longitude: 36.817223 }),
  });
  assert.equal(spatialRes.status, 200);
  const spatialJson = await spatialRes.json();
  console.log("3b. Lakebase PostGIS POST /api/v1/spatial/intersect:", spatialRes.status, JSON.stringify(spatialJson).slice(0, 120));

  // Verify Neon Realtime config & query sealing
  const rtCfgRes = await fetch(`${BASE_URL}/api/v1/realtime/config`);
  assert.equal(rtCfgRes.status, 200);
  const rtCfg = await rtCfgRes.json();
  assert.equal(rtCfg.enabled, true);
  assert.ok(rtCfg.realtimeUrl.startsWith("wss://"));
  console.log("4a. Neon Realtime Config:", JSON.stringify(rtCfg));

  const sealRes = await fetch(`${BASE_URL}/api/v1/realtime/exports`, { method: "POST" });
  assert.equal(sealRes.status, 200);
  const { sealedQuery, realtimeUrl } = await sealRes.json();
  assert.ok(sealedQuery?.capability && sealedQuery?.queryFingerprint);
  console.log("4b. Neon Realtime Sealed Query fingerprint:", sealedQuery.queryFingerprint);

  // Subscribe live over WebSocket
  client = createRealtimeClient({ url: realtimeUrl });
  sub = client.subscribe(sealedQuery);
  await sub.awaitRows(() => sub.getState().status === "live", 15_000);
  const initialCount = sub.getSnapshot().data?.length ?? 0;
  console.log("4c. Neon Realtime Live Subscription connected (status=live), initial rows:", initialCount);

  // Verify Neon Object Storage upload -> Lakebase Postgres insert -> Realtime txid push
  const exportRes = await fetch(`${BASE_URL}/api/v1/exports`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ scope: "counties" }),
  });
  assert.equal(exportRes.status, 201);
  const created = await exportRes.json();
  createdId = created.id;
  assert.ok(created.txid, "Expected txid from INSERT RETURNING pg_current_xact_id()::text");
  assert.ok(created.download_url, "Expected presigned download_url");
  console.log("5a. Neon Object Storage + Postgres POST /api/v1/exports:", exportRes.status, "id:", created.id, "key:", created.object_key, "size_bytes:", created.size_bytes, "txid:", created.txid);

  // Wait for Neon Realtime to deliver the committed txid
  await sub.awaitTxId(created.txid, 15_000);
  const liveRows = sub.getSnapshot().data ?? [];
  const foundInRealtime = liveRows.some((r) => String(r.id) === String(created.id));
  assert.equal(foundInRealtime, true, "Expected created row in Neon Realtime live snapshot");
  console.log("5b. Neon Realtime awaitTxId succeeded; live snapshot now has rows:", liveRows.length);

  // Verify presigned S3 GET download from Neon Object Storage
  const dlRes = await fetch(created.download_url);
  assert.equal(dlRes.status, 200);
  const dlGeoJson = await dlRes.json();
  assert.equal(dlGeoJson.features?.length, 47);
  console.log("5c. Neon Object Storage Presigned GET:", dlRes.status, "features downloaded:", dlGeoJson.features.length);

  // Verify GET /api/v1/exports list endpoint
  const listRes = await fetch(`${BASE_URL}/api/v1/exports`);
  assert.equal(listRes.status, 200);
  const listJson = await listRes.json();
  assert.ok(listJson.exports.some((e) => e.id === created.id));
  console.log("5d. GET /api/v1/exports:", listRes.status, "bucket:", listJson.bucket, "count:", listJson.exports.length);

  // Clean up test export and confirm deletion across Postgres + Object Storage
  const delRes = await fetch(`${BASE_URL}/api/v1/exports/${created.id}`, { method: "DELETE" });
  assert.equal(delRes.status, 200);
  const delJson = await delRes.json();
  createdId = undefined;
  const postDelGet = await fetch(created.download_url);
  assert.notEqual(postDelGet.status, 200, "Expected deleted S3 object to return non-200");
  console.log("5e. DELETE /api/v1/exports:", delRes.status, JSON.stringify(delJson), "post-delete S3 status:", postDelGet.status);

  console.log("ALL END-TO-END NEON SERVICE CHECKS PASSED.");
} finally {
  if (createdId) {
    try {
      await fetch(`${BASE_URL}/api/v1/exports/${createdId}`, { method: "DELETE" });
    } catch {
      // ignore
    }
  }
  sub?.unsubscribe();
  client?.close();
  appProc.kill("SIGTERM");
  await Promise.race([
    new Promise((r) => appProc.once("exit", r)),
    new Promise((r) =>
      setTimeout(() => {
        appProc.kill("SIGKILL");
        r();
      }, 4000)
    ),
  ]);
  appProc.stdout?.destroy();
  appProc.stderr?.destroy();
}
process.exit(0);
