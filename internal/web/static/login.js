(() => {
  "use strict";

  const form = document.getElementById("login-form");
  const errBox = document.getElementById("login-error");
  const btn = document.getElementById("login-btn");

  function showError(msg) {
    errBox.textContent = msg;
    errBox.classList.remove("hidden");
  }

  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    errBox.classList.add("hidden");
    btn.disabled = true;

    const username = document.getElementById("username").value.trim();
    const password = document.getElementById("password").value;

    try {
      const resp = await fetch("/api/login", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ username, password }),
      });
      const data = await resp.json().catch(() => ({}));
      if (!resp.ok) {
        showError(data.error || "登录失败，请检查用户名和密码");
        return;
      }
      window.location.assign("/");
    } catch {
      showError("网络异常，请稍后重试");
    } finally {
      btn.disabled = false;
    }
  });
})();
