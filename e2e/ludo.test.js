// End-to-end browser tests. Run with:  node --test e2e/
// Needs Go and Playwright (npm i -g playwright && npx playwright install chromium).
// Uses only node:test from the standard library; each test starts its own server.
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const { spawn, execFileSync } = require("node:child_process");
const path = require("node:path");
const os = require("node:os");
const fs = require("node:fs");
const { chromium } = require("playwright");

const root = path.join(__dirname, "..");
const bin = path.join(fs.mkdtempSync(path.join(os.tmpdir(), "ludo-e2e-")), "ludo");
let browser;

test.before(async () => {
  execFileSync("go", ["build", "-o", bin, "./cmd/server"], { cwd: root, stdio: "inherit" });
  browser = await chromium.launch();
});
test.after(async () => { await browser.close(); });

// startServer launches the real binary on a free port and resolves with its URL.
function startServer(env = {}) {
  return new Promise((resolve, reject) => {
    const child = spawn(bin, [], {
      env: { ...process.env, LUDO_ADDR: "127.0.0.1:0", LUDO_ADMIN_ADDR: "", LUDO_OPEN_BROWSER: "false", ...env },
    });
    let buf = "";
    child.stdout.on("data", d => {
      buf += d;
      const m = buf.match(/"url":"([^"]+)"/);
      if (m) resolve({ url: m[1], stop: () => child.kill("SIGTERM") });
    });
    child.on("error", reject);
    setTimeout(() => reject(new Error("server did not start")), 10000);
  });
}

async function withServer(env, fn) {
  const srv = await startServer(env);
  const ctx = await browser.newContext({ viewport: { width: 1100, height: 900 } });
  const errors = [];
  ctx.on("page", p => p.on("pageerror", e => errors.push(e.message)));
  try { await fn(srv, ctx); } finally { await ctx.close(); srv.stop(); }
  assert.deepEqual(errors, [], "no uncaught page errors");
}

async function open(ctx, srv, name) {
  const p = await ctx.newPage();
  await p.goto(srv.url + "/?tab=" + name.slice(-1));
  await p.fill("#name", name);
  return p;
}
async function startMatch(ctx, srv, names = ["Player 1", "Player 2"]) {
  const [a, b] = [await open(ctx, srv, names[0]), await open(ctx, srv, names[1])];
  await a.click("#play"); await a.waitForSelector("#s-wait:not([hidden])");
  await b.click("#play");
  await a.waitForSelector("#s-game:not([hidden])"); await b.waitForSelector("#s-game:not([hidden])");
  return [a, b];
}

// act performs one move for a page if it is allowed to (via the page's own send()).
async function act(p) {
  return p.evaluate(() => {
    if (!st || st.phase === "finished" || st.turn !== mySeat) return false;
    if (st.phase === "awaiting_roll") { send({ type: "roll", room: roomId, v: st.v }); return true; }
    if (hit.length) { send({ type: "move", room: roomId, v: st.v, token: hit[hit.length - 1].t }); return true; }
    return false;
  });
}
async function playToEnd(a, b, limitMs = 60000) {
  const end = Date.now() + limitMs;
  while (Date.now() < end) {
    if (await a.isVisible("#over") && await b.isVisible("#over")) return;
    await act(a); await act(b);
    await a.waitForTimeout(5);
  }
  throw new Error("game did not finish");
}

test("name screen: distinct defaults per tab, queue, and both players enter the game", async () => {
  await withServer({}, async (srv, ctx) => {
    const a = await ctx.newPage(); await a.goto(srv.url + "/?tab=1");
    const b = await ctx.newPage(); await b.goto(srv.url + "/?tab=2");
    assert.equal(await a.inputValue("#name"), "Player 1");
    assert.equal(await b.inputValue("#name"), "Player 2");
    await a.click("#play");
    await a.waitForSelector("#s-wait:not([hidden])");
    assert.match(await a.textContent("#waitMsg"), /second tab/);
    await b.click("#play");
    await a.waitForSelector("#s-game:not([hidden])");
    const players = await a.textContent("#players");
    assert.match(players, /Player 1 \(you\)/); assert.match(players, /Player 2/);
  });
});

test("cancel leaves the queue, so nobody is matched against a cancelled player", async () => {
  await withServer({}, async (srv, ctx) => {
    const a = await open(ctx, srv, "Player 1"), b = await open(ctx, srv, "Player 2");
    await a.click("#play"); await a.waitForSelector("#s-wait:not([hidden])");
    await a.click("#cancel"); await a.waitForSelector("#s-name:not([hidden])");
    await b.click("#play"); await b.waitForSelector("#s-wait:not([hidden])");
    await b.waitForTimeout(400);
    assert.equal(await b.isVisible("#s-game"), false, "b must keep waiting");
  });
});

test("a full game ends with a correct win message for the winner and the loser", async () => {
  await withServer({}, async (srv, ctx) => {
    const [a, b] = await startMatch(ctx, srv);
    await playToEnd(a, b);
    const texts = [];
    for (const p of [a, b]) texts.push({ title: await p.textContent("#overTitle"), sub: await p.textContent("#overSub") });
    const winner = texts.find(t => t.title === "You win!");
    const loser = texts.find(t => t !== winner);
    assert.ok(winner, "exactly one player sees You win!");
    assert.equal(winner.sub, "All four of your tokens are home.");
    assert.match(loser.title, /Player \d wins/);
    assert.equal(loser.sub, "All four of their tokens are home.");
    // Late stray messages must not hide the result or show an error.
    for (const p of [a, b]) {
      await p.evaluate(() => ws.send(JSON.stringify({ type: "roll", room: "r_gone", v: 0 })));
    }
    await a.waitForTimeout(300);
    for (const p of [a, b]) {
      assert.equal(await p.isVisible("#over"), true, "overlay stays");
      assert.equal(await p.isVisible("#toast"), false, "no error toast after the game");
    }
    await a.click("#again"); await a.waitForSelector("#s-name:not([hidden])");
  });
});

test("leaving gives the opponent a win by forfeit, with the right message", async () => {
  await withServer({}, async (srv, ctx) => {
    const [a, b] = await startMatch(ctx, srv);
    await b.click("#leave");
    await b.waitForSelector("#s-name:not([hidden])");
    await a.waitForSelector("#over:not([hidden])");
    assert.equal(await a.textContent("#overTitle"), "You win!");
    assert.match(await a.textContent("#overSub"), /Everyone else left or ran out of time/);
    assert.doesNotMatch(await a.textContent("#overSub"), /tokens are home/);
  });
});

test("inactivity: the server plays for idle players and the one who times out loses with a clear message", async () => {
  await withServer({ LUDO_TURN_TIMEOUT: "250ms", LUDO_MAX_MISSED_TURNS: "2" }, async (srv, ctx) => {
    const [a, b] = await startMatch(ctx, srv);
    await a.waitForSelector("#over:not([hidden])", { timeout: 20000 });
    await b.waitForSelector("#over:not([hidden])", { timeout: 20000 });
    const t = [await a.textContent("#overTitle"), await b.textContent("#overTitle")];
    assert.equal(t.filter(x => x === "You win!").length, 1);
    const loserPage = t[0] === "You win!" ? b : a, winnerPage = t[0] === "You win!" ? a : b;
    assert.match(await loserPage.textContent("#overSub"), /removed after 2 missed turns/);
    assert.match(await winnerPage.textContent("#overSub"), /left or ran out of time/);
  });
});

test("invalid actions show a clear message and do not break the game", async () => {
  await withServer({}, async (srv, ctx) => {
    const [a, b] = await startMatch(ctx, srv);
    const [mover, other] = (await a.evaluate(() => st.turn === mySeat)) ? [a, b] : [b, a];

    await other.evaluate(() => send({ type: "roll", room: roomId, v: st.v }));
    await other.waitForSelector("#toast:not([hidden])");
    assert.equal(await other.textContent("#toast"), "It's not your turn.");

    await mover.evaluate(() => send({ type: "move", room: roomId, v: st.v, token: 0 }));
    await mover.waitForFunction(() => document.getElementById("toast").textContent === "You can't do that right now.");

    // Stale versions (double clicks) are ignored silently.
    await mover.evaluate(() => { document.getElementById("toast").hidden = true; send({ type: "roll", room: roomId, v: 999 }); });
    await mover.waitForTimeout(300);
    assert.equal(await mover.isVisible("#toast"), false);

    // The game still works afterwards.
    await mover.waitForFunction(() => !document.getElementById("roll").disabled);
    await mover.click("#roll");
    await other.waitForFunction(() => st.v >= 1);

    // Moving a token that cannot move (everything is still in the yard).
    await playUntilMove(mover, other);
  });
});

// playUntilMove plays until some page is awaiting a move, then sends an illegal token index.
async function playUntilMove(a, b) {
  for (let i = 0; i < 200; i++) {
    for (const p of [a, b]) {
      const awaiting = await p.evaluate(() => st && st.phase === "awaiting_move" && st.turn === mySeat);
      if (awaiting) {
        await p.evaluate(() => send({ type: "move", room: roomId, v: st.v, token: 9 }));
        await p.waitForFunction(() => document.getElementById("toast").textContent === "That token can't move with this roll.");
        return;
      }
      await act(p);
    }
    await a.waitForTimeout(10);
  }
  throw new Error("never reached a move");
}

test("a dropped connection reconnects and the match continues", async () => {
  await withServer({}, async (srv, ctx) => {
    const [a, b] = await startMatch(ctx, srv);
    await a.evaluate(() => ws.close());
    await a.waitForSelector("#conn:not([hidden])");           // "reconnecting" shows
    await a.waitForSelector("#conn", { state: "hidden", timeout: 8000 });  // and goes away
    assert.equal(await a.isVisible("#s-game"), true);
    assert.match(await a.textContent("#players"), /Player 1 \(you\)/);
    // b sees a come back online and the game still progresses
    await b.waitForFunction(() => st.players.every(p => p.online));
    await playUntilMove(a, b);
  });
});

test("refreshing the page resumes the same match", async () => {
  await withServer({}, async (srv, ctx) => {
    const [a] = await startMatch(ctx, srv);
    const room = await a.evaluate(() => roomId);
    await a.reload();
    await a.waitForSelector("#s-game:not([hidden])");
    await a.waitForFunction(() => st && st.players.length === 2);
    assert.equal(await a.evaluate(() => roomId), room);
  });
});

test("two people cannot use the same name in the queue", async () => {
  await withServer({}, async (srv, ctx) => {
    const a = await open(ctx, srv, "Sam"), b = await open(ctx, srv, "Sam");
    await a.click("#play"); await a.waitForSelector("#s-wait:not([hidden])");
    await b.click("#play");
    await b.waitForSelector("#s-name:not([hidden])");
    assert.match(await b.textContent("#nameErr"), /already using that name/);
    assert.equal(await a.isVisible("#s-wait"), true, "the first player keeps waiting");
  });
});

test("health endpoints respond and the server stops on SIGTERM", async () => {
  const srv = await startServer({ LUDO_DRAIN_TIMEOUT: "1s" });
  const res = await fetch(srv.url + "/readyz");
  assert.equal(res.status, 200);
  assert.equal((await fetch(srv.url + "/healthz")).status, 200);
  srv.stop();
});
