// 「渠道已退款」浏览器一段（refund_click.sh 的第 2 步）：在后台页面上真点按钮。
// 跑法：ego-browser nodejs -e "await import('file:///<本目录>/refund_click.mjs')"
// 输入只从同目录的 .state.json 读（prepare 写的，0600、被 git 忽略）：ego-browser 不继承 shell 的环境变量。
// 结束时打印一行 JSON：ok 为 true 才算通过；库里的收口由 refund_click.sh verify 核对。
const fs = await import("node:fs/promises");
const S = JSON.parse(await fs.readFile(new URL("./.state.json", import.meta.url), "utf8"));
const ui = S.admin_ui.replace(/\/*$/, "/");
const task = await taskSpace("refund-click");
const page = await task.newPage();
const steps = [];
const step = (name, ok, detail = "") => steps.push({ name, ok, detail: String(detail).slice(0, 200) });

try {
  // 登录
  await page.goto(ui + "#/billing/arrears?s=suspense", { timeout: 60000 });
  // 同一浏览器上次登录过会直接进页面（refresh cookie 还在）；没登录才填表
  await page.waitForFunction((email) => Boolean(document.querySelector("#login-email")) || document.body.innerText.includes(email), S.user_email, { timeout: 30000 });
  if (await page.evaluate(() => Boolean(document.querySelector("#login-email")))) {
    await page.fill("#login-email", S.admin_email);
    await page.fill("#login-password", S.admin_pass);
    await page.click("loc=css:form button[type=submit]");
  }
  await page.waitForFunction((email) => document.body.innerText.includes(email), S.user_email, { timeout: 30000 });
  step("登录后在待处理到账里看到这笔", true, S.user_email);

  // 点这一行的「渠道已退款」
  const clicked = await page.evaluate((email) => {
    const row = [...document.querySelectorAll("tr")].find((tr) => tr.innerText.includes(email));
    const btn = row && [...row.querySelectorAll("button")].find((b) => b.innerText.trim() === "渠道已退款");
    if (!btn) return false;
    btn.click();
    return true;
  }, S.user_email);
  step("点「渠道已退款」", clicked);
  if (!clicked) throw new Error("找不到按钮");
  await page.waitForSelector("loc=css:dialog[open] textarea", { state: "visible", timeout: 10000 });
  const dialog = await page.evaluate(() => document.querySelector("dialog[open]")?.innerText ?? "");
  step("确认框写明不进余额", dialog.includes("标记为渠道已原路退款") && dialog.includes("不会进"), dialog);

  // 原因太短：页面拦下，不发请求
  await page.fill("loc=css:dialog[open] textarea", "短");
  const confirm = () =>
    page.evaluate(() => {
      const b = [...document.querySelectorAll("dialog[open] button")].find((x) => x.innerText.trim() === "确认已退款");
      b?.click();
      return Boolean(b);
    });
  await confirm();
  await page.waitForFunction(() => /至少 \d+ 个字/.test(document.querySelector("dialog[open]")?.innerText ?? ""), undefined, { timeout: 5000 });
  step("原因太短被页面拦下", true);

  // 正确原因
  await page.fill("loc=css:dialog[open] textarea", S.reason);
  await confirm();
  await page.waitForFunction(() => document.body.innerText.includes("已标记为渠道已原路退款"), undefined, { timeout: 15000 });
  step("提示「已标记为渠道已原路退款」", true);
  await page.waitForFunction(() => !document.querySelector("dialog[open]"), undefined, { timeout: 5000 });

  // 切到「渠道已退款」筛选，这笔在里面
  await page.goto(ui + "#/billing/arrears?s=refunded", { timeout: 30000 });
  await page.waitForFunction((email) => document.body.innerText.includes(email), S.user_email, { timeout: 15000 });
  const rowText = await page.evaluate((email) => [...document.querySelectorAll("tr")].find((tr) => tr.innerText.includes(email))?.innerText ?? "", S.user_email);
  step("「渠道已退款」筛选里有这笔、不再有操作按钮", rowText.includes("渠道已退款") && !rowText.includes("转入余额"), rowText);
} catch (e) {
  step("异常", false, e?.message ?? e);
} finally {
  await page.close();
}
console.log(JSON.stringify({ ok: steps.every((s) => s.ok), steps }, null, 1));
