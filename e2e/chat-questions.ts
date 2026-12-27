import { createHash, randomUUID } from "node:crypto";
import { expect, type Browser, type Page } from "@playwright/test";
import pg from "pg";
import { API_BASE, TestApiClient } from "./fixtures";

export async function checkPrivateChatQuestion(
  page: Page, browser: Browser, owner: TestApiClient, workspace: string, slug: string, guestToken: string,
) {
  await page.setViewportSize({ width: 1440, height: 960 });
  // Only the isolated CI database supplies a synthetic running turn. No model
  // or live daemon is needed. All card writes go through authenticated HTTP.
  if (!process.env.DATABASE_URL) throw new Error("Set DATABASE_URL to the isolated E2E database");
  const db = new pg.Client(process.env.DATABASE_URL);
  await db.connect();
  const other = new TestApiClient();
  const device = await browser.newContext({ viewport: { width: 1280, height: 900 } });
  const run = randomUUID();
  const agent = randomUUID();
  const session = randomUUID();
  const turn = randomUUID();
  let runtime: string | undefined;
  let view: string | undefined;
  try {
    await other.login(`chat-member-${run}@localhost`, "Another member");
    await owner.addMemberByEmail(other.getEmail());
    const headers = (client: TestApiClient) => ({
      Authorization: `Bearer ${client.getToken()}`, "X-Workspace-ID": workspace,
    });
    const user = (await db.query('SELECT id FROM "user" WHERE email=$1', [owner.getEmail()])).rows[0].id;
    runtime = await owner.seedRuntime("Question fixture");
    await db.query(
      `INSERT INTO agent (id, workspace_id, name, description, instructions, runtime_mode, runtime_config,
        runtime_id, visibility, permission_mode, max_concurrent_tasks, owner_id)
       VALUES ($1,$2,'Report assistant','','','local','{}',$3,'workspace','public_to',1,$4)`,
      [agent, workspace, runtime, user],
    );
    await db.query("INSERT INTO agent_invocation_target (agent_id,target_type,target_id) VALUES ($1,'workspace',$2)", [agent, workspace]);
    await db.query(
      "INSERT INTO chat_session (id,workspace_id,agent_id,creator_id,title,status) VALUES ($1,$2,$3,$4,'Exports','active')",
      [session, workspace, agent, user],
    );
    await db.query(
      `INSERT INTO agent_task_queue (id,agent_id,runtime_id,chat_session_id,status,priority,started_at)
       VALUES ($1,$2,$3,$4,'running',0,now())`, [turn, agent, runtime, session],
    );
    const token = `mat_${randomUUID()}`;
    await db.query(
      `INSERT INTO task_token (token_hash,task_id,agent_id,workspace_id,user_id,expires_at)
       VALUES ($1,$2,$3,$4,$5,now()+interval '5 minutes')`,
      [createHash("sha256").update(token).digest("hex"), turn, agent, workspace, user],
    );
    const pending = `${API_BASE}/api/chat/questions`;
    const ask = () => page.request.post(pending, {
      headers: { Authorization: `Bearer ${token}` },
      data: { questions: [{ id: "format", title: "Choose export format", options: [
        { id: "pdf", label: "PDF" }, { id: "csv", label: "CSV" },
      ] }] },
    });
    const posted = await ask();
    expect(posted.status()).toBe(201);
    const receipt = await posted.json();
    expect(receipt.chat_session_id).toBe(session);
    expect(await (await ask()).json()).toEqual(receipt);
    const message = receipt.message_id;
    await db.query("UPDATE agent_task_queue SET status='completed', completed_at=now() WHERE id=$1", [turn]);

    const path = `/api/chat/sessions/${session}/questions/${message}`;
    const submit = (client: TestApiClient) => page.request.post(API_BASE + path, {
      headers: headers(client), data: { action: "answer", answers: [{ question_id: "format", option_ids: ["pdf"] }] },
    });
    const guest = { Authorization: `Bearer ${guestToken}`, "X-Workspace-ID": workspace };
    expect((await page.request.get(pending, { headers: guest })).status()).toBe(403);
    expect((await page.request.post(API_BASE + path, { headers: guest, data: { action: "dismiss" } })).status()).toBe(403);
    const unseen = await page.request.get(pending, { headers: headers(other) });
    expect(unseen.status()).toBe(200);
    expect(await unseen.json()).toEqual([]);
    expect((await submit(other)).status()).toBe(403);

    const created = await page.request.post(`${API_BASE}/api/issue-views`, {
      headers: headers(owner),
      data: { name: "待我回答", scope_type: "workspace", visibility: "workspace", query: {}, display: {} },
    });
    expect(created.status()).toBe(201);
    view = (await created.json()).id;
    const list = `/${slug}/issues?view=${view}`;
    await page.addInitScript((token) => {
      localStorage.setItem("multica_token", token!);
      localStorage.setItem("multica:chat:isOpen", "false");
    }, owner.getToken());
    await page.goto(list, { waitUntil: "domcontentloaded" });
    const link = page.getByRole("button", { name: /Choose export format/ });
    await expect(link).toBeVisible({ timeout: 15000 });
    await link.click();
    const card = `[data-chat-question="${message}"]`;
    await expect(page.locator(card)).toBeVisible();
    await page.reload({ waitUntil: "domcontentloaded" });
    await expect(page.locator(card)).toBeVisible();

    // A second storage partition opens the same question in the floating
    // window, then misses the answer while offline.
    const floating = await device.newPage();
    await floating.addInitScript(({ token, session, agent, slug, user }) => {
      localStorage.setItem("multica_token", token!);
      localStorage.setItem("multica_v1_layout_override", JSON.stringify({ state: { classicByUserId: { [user]: true } }, version: 0 }));
      localStorage.setItem("multica:chat:isOpen", "true");
      localStorage.setItem("multica:chat:floatingChatEnabled", "true");
      localStorage.setItem(`multica:chat:activeSessionId:${slug}`, session);
      localStorage.setItem(`multica:chat:selectedAgentId:${slug}`, agent);
    }, { token: owner.getToken(), session, agent, slug, user });
    await floating.goto(new URL(`/${slug}/agents`, page.url()).href, { waitUntil: "domcontentloaded" });
    await expect(floating.locator(card).getByRole("radio", { name: /PDF/ })).toBeVisible({ timeout: 15000 });
    await device.setOffline(true);
    await page.locator(card).getByRole("radio", { name: /PDF/ }).click();
    const result = page.waitForResponse((r) => new URL(r.url()).pathname === path && r.request().method() === "POST");
    await page.locator(card).getByTestId("agent-question-submit").click();
    expect((await result).status()).toBe(200);
    expect((await submit(owner)).status()).toBe(409);
    await device.setOffline(false);
    const settled = floating.locator(card).getByTestId("agent-question-answered");
    await expect(settled).toBeVisible({ timeout: 15000 });
    await floating.reload({ waitUntil: "domcontentloaded" });
    await expect(settled).toBeVisible({ timeout: 15000 });
    await settled.getByRole("button").first().click();
    await expect(settled).toContainText("PDF");
    expect(await (await page.request.get(pending, { headers: headers(owner) })).json()).toEqual([]);
    const continued = await db.query(
      `SELECT m.content FROM agent_task_queue t
       LEFT JOIN chat_message m ON m.task_id=t.id AND m.role='user'
       WHERE t.chat_session_id=$1 AND t.id<>$2`, [session, turn],
    );
    expect(continued.rowCount).toBe(1);
    expect(continued.rows[0].content).toContain("PDF");
  } finally {
    await device.close();
    if (view) await db.query("DELETE FROM issue_view WHERE id=$1", [view]);
    await db.query("DELETE FROM task_token WHERE task_id=$1", [turn]);
    await db.query("DELETE FROM chat_message WHERE chat_session_id=$1", [session]);
    await db.query("DELETE FROM agent_task_queue WHERE chat_session_id=$1", [session]);
    await db.query("DELETE FROM chat_session WHERE id=$1", [session]);
    await db.query("DELETE FROM agent_invocation_target WHERE agent_id=$1", [agent]);
    await db.query("DELETE FROM agent WHERE id=$1", [agent]);
    if (runtime) await db.query("DELETE FROM agent_runtime WHERE id=$1", [runtime]);
    await db.end();
    await other.cleanup();
  }
}
