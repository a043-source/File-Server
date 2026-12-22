(function () {
  "use strict";

  var page = document.body.dataset.page || "";
  var csrfMeta = document.querySelector('meta[name="csrf-token"]');
  var csrf = csrfMeta ? csrfMeta.content : "";

  function showMessage(text, kind) {
    var el = document.querySelector("[data-message]");
    if (!el) {
      return;
    }
    el.textContent = text || "";
    el.classList.remove("error", "ok");
    if (kind === "error") {
      el.classList.add("error");
    }
    if (kind === "ok") {
      el.classList.add("ok");
    }
  }

  async function api(url, options) {
    var opts = options || {};
    var method = opts.method || "GET";
    var headers = {};
    var init = { method: method, headers: headers, credentials: "same-origin" };
    if (opts.formData) {
      init.body = opts.formData;
    } else if (opts.body !== undefined) {
      headers["Content-Type"] = "application/json";
      init.body = JSON.stringify(opts.body);
    }
    if (method !== "GET" && csrf) {
      headers["X-CSRF-Token"] = csrf;
    }

    var res;
    try {
      res = await fetch(url, init);
    } catch (err) {
      throw new Error("Der Server ist nicht erreichbar. Bitte versuche es erneut.");
    }

    var contentType = res.headers.get("content-type") || "";
    var data = null;
    if (contentType.indexOf("application/json") !== -1) {
      data = await res.json().catch(function () {
        return null;
      });
    } else {
      data = await res.text();
    }
    if (!res.ok) {
      var msg = "Die Anfrage ist fehlgeschlagen.";
      if (data && typeof data === "object" && typeof data.error === "string" && data.error) {
        msg = data.error;
      }
      var error = new Error(msg);
      error.status = res.status;
      throw error;
    }
    return data;
  }

  function formatSize(bytes) {
    if (typeof bytes !== "number" || !isFinite(bytes) || bytes < 0) {
      return "";
    }
    if (bytes < 1024) {
      return bytes + " Bytes";
    }
    var units = ["KB", "MB", "GB", "TB"];
    var value = bytes / 1024;
    var i = 0;
    while (value >= 1024 && i < units.length - 1) {
      value /= 1024;
      i += 1;
    }
    return new Intl.NumberFormat("de-DE", { maximumFractionDigits: 1 }).format(value) + " " + units[i];
  }

  function formatDate(value) {
    var d = new Date(value);
    if (Number.isNaN(d.getTime())) {
      return "";
    }
    return d.toLocaleString("de-DE", { dateStyle: "medium", timeStyle: "short" });
  }

  function setupLogout() {
    document.querySelectorAll("[data-logout]").forEach(function (btn) {
      btn.addEventListener("click", async function () {
        btn.disabled = true;
        try {
          await api("/api/logout", { method: "POST" });
        } catch (err) {
          // Auch bei einem Fehler zur Anmeldung zurückkehren.
        }
        window.location.assign("/");
      });
    });
  }

  function initLogin() {
    var form = document.querySelector('form[data-form="login"]');
    if (!form) {
      return;
    }
    form.addEventListener("submit", async function (ev) {
      ev.preventDefault();
      var btn = form.querySelector('button[type="submit"]');
      var username = form.elements.username.value;
      var password = form.elements.password.value;
      if (btn) {
        btn.disabled = true;
      }
      try {
        await api("/api/login", { method: "POST", body: { username: username, password: password } });
        window.location.assign("/");
      } catch (err) {
        showMessage(err.message, "error");
        if (btn) {
          btn.disabled = false;
        }
      }
    });
  }

  function initFiles() {
    var tbody = document.querySelector("[data-files]");
    if (!tbody) {
      return;
    }
    var table = document.querySelector("[data-file-table]");
    var emptyEl = document.querySelector("[data-empty]");
    var crumb = document.querySelector("[data-breadcrumb]");
    var uploadForm = document.querySelector("[data-upload-form]");
    var newFolderBtn = document.querySelector("[data-new-folder]");

    var scope = document.body.dataset.scope || "shared";
    var canWrite = document.body.dataset.canWrite === "true";
    var isStart = document.body.dataset.start === "true";
    var myFolder = document.body.dataset.myFolder || "";
    var myLabel = document.body.dataset.myLabel || "";
    var params = new URLSearchParams(window.location.search);
    var currentPath = params.get("path") || "";

    // listScope und listPath sagen, welcher Ordner gerade in der Liste steht.
    // Auf der Startseite ist das der gemeinsame Ordner, auch in Unterordnern.
    var listScope = isStart ? "shared" : scope;
    var listPath = currentPath;

    function filesUrl(p) {
      var q = new URLSearchParams();
      q.set("scope", scope);
      if (p) {
        q.set("path", p);
      }
      return "/files?" + q.toString();
    }

    function folderUrl(forScope, p) {
      if (forScope === listScope) {
        return filesUrl(p);
      }
      var q = new URLSearchParams();
      q.set("scope", forScope);
      if (p) {
        q.set("path", p);
      }
      return "/files?" + q.toString();
    }

    function downloadUrl(p, forScope) {
      var q = new URLSearchParams();
      q.set("scope", forScope || listScope);
      q.set("path", p);
      return "/api/download?" + q.toString();
    }

    function fullPath(name) {
      return listPath ? listPath + "/" + name : name;
    }

    function makeActions(entry, entryPath, entryScope, opts) {
      var actions = opts || {};
      var wrap = document.createElement("span");
      wrap.className = "entry-actions";
      if (entry.is_dir && !actions.noOpen) {
        var open = document.createElement("a");
        open.className = "button small";
        open.href = folderUrl(entryScope, entryPath);
        open.textContent = "Öffnen";
        wrap.appendChild(open);
      } else if (!entry.is_dir) {
        var dl = document.createElement("a");
        dl.className = "button small";
        dl.href = downloadUrl(entryPath, entryScope);
        dl.setAttribute("download", entry.name);
        dl.textContent = "Herunterladen";
        wrap.appendChild(dl);
      }
      if (!canWrite || actions.noEdit) {
        return wrap;
      }

      var renameBtn = document.createElement("button");
      renameBtn.type = "button";
      renameBtn.className = "button small";
      renameBtn.textContent = "Umbenennen";
      renameBtn.addEventListener("click", async function () {
        var raw = window.prompt('Neuer Name für "' + entry.name + '":', entry.name);
        if (raw === null) {
          return;
        }
        var newName = raw.trim();
        if (!newName || newName === entry.name) {
          return;
        }
        renameBtn.disabled = true;
        try {
          await api("/api/rename", {
            method: "POST",
            body: { scope: entryScope, path: entryPath, new_name: newName }
          });
          showMessage("Der Name wurde geändert.", "ok");
          renameBtn.disabled = false;
          await load();
        } catch (err) {
          showMessage(err.message, "error");
          renameBtn.disabled = false;
        }
      });
      wrap.appendChild(renameBtn);

      var deleteBtn = document.createElement("button");
      deleteBtn.type = "button";
      deleteBtn.className = "button danger small";
      deleteBtn.textContent = "Löschen";
      deleteBtn.addEventListener("click", async function () {
        var extra = entry.is_dir ? " Der Ordner und sein ganzer Inhalt werden gelöscht." : "";
        if (!window.confirm('"' + entry.name + '" wirklich löschen?' + extra)) {
          return;
        }
        deleteBtn.disabled = true;
        try {
          await api("/api/delete", {
            method: "POST",
            body: { scope: entryScope, path: entryPath }
          });
          showMessage("Wurde gelöscht.", "ok");
          deleteBtn.disabled = false;
          await load();
        } catch (err) {
          showMessage(err.message, "error");
          deleteBtn.disabled = false;
        }
      });
      wrap.appendChild(deleteBtn);
      return wrap;
    }

    function renderBreadcrumb() {
      crumb.textContent = "";
      var rootLink = document.createElement("a");
      rootLink.href = filesUrl("");
      rootLink.textContent = "Start";
      crumb.appendChild(rootLink);

      var parts = listPath.split("/").filter(function (part) {
        return part !== "";
      });
      var acc = "";
      parts.forEach(function (part) {
        acc = acc ? acc + "/" + part : part;
        var sep = document.createElement("span");
        sep.className = "sep";
        sep.textContent = "/";
        sep.setAttribute("aria-hidden", "true");
        crumb.appendChild(sep);
        var a = document.createElement("a");
        a.href = filesUrl(acc);
        a.textContent = part;
        crumb.appendChild(a);
      });
    }

    function renderRow(entry, entryPath, entryScope, isPrivate) {
      var tr = document.createElement("tr");

      var nameTd = document.createElement("td");
      var nameLink = document.createElement("a");
      nameLink.className = "entry-name";
      if (entry.is_dir) {
        nameLink.href = folderUrl(entryScope, entryPath);
      } else {
        nameLink.href = downloadUrl(entryPath, entryScope);
        nameLink.setAttribute("download", entry.name);
      }
      var kind = document.createElement("span");
      kind.className = "entry-kind";
      kind.textContent = entry.is_dir ? "Ordner" : "Datei";
      var nameText = document.createElement("span");
      nameText.textContent = entry.name + (entry.is_dir ? "/" : "");
      nameLink.appendChild(kind);
      nameLink.appendChild(nameText);
      if (isPrivate) {
        var priv = document.createElement("span");
        priv.className = "entry-kind private";
        priv.textContent = "Privat";
        nameLink.appendChild(priv);
      }
      nameTd.appendChild(nameLink);
      tr.appendChild(nameTd);

      var sizeTd = document.createElement("td");
      sizeTd.textContent = entry.is_dir ? "–" : formatSize(entry.size);
      tr.appendChild(sizeTd);

      var dateTd = document.createElement("td");
      dateTd.textContent = formatDate(entry.modified);
      tr.appendChild(dateTd);

      var actionsTd = document.createElement("td");
      actionsTd.className = "actions";
      actionsTd.appendChild(makeActions(entry, entryPath, entryScope, {}));
      tr.appendChild(actionsTd);
      return tr;
    }

    async function load() {
      tbody.textContent = "";
      table.hidden = false;
      emptyEl.hidden = true;

      var loadingRow = document.createElement("tr");
      var loadingCell = document.createElement("td");
      loadingCell.colSpan = 4;
      loadingCell.textContent = "Lade Dateien …";
      loadingRow.appendChild(loadingCell);
      tbody.appendChild(loadingRow);

      try {
        var rows = [];
        // Auf der Startseite stehen die eigenen Dateien oben in derselben Liste.
        if (myFolder && listPath === "") {
          try {
            var mine = await api("/api/files?scope=" + encodeURIComponent(myFolder) + "&path=");
            if (Array.isArray(mine)) {
              mine.forEach(function (entry) {
                rows.push({ entry: entry, path: entry.name, scope: myFolder, priv: true });
              });
            }
          } catch (err) {
            if (!(err && err.status === 403)) {
              showMessage(err.message, "error");
            }
          }
        }
        var url = "/api/files?scope=" + encodeURIComponent(listScope) + "&path=" + encodeURIComponent(listPath);
        var entries = await api(url);
        if (!Array.isArray(entries)) {
          throw new Error("Die Dateiliste konnte nicht gelesen werden.");
        }
        entries.forEach(function (entry) {
          rows.push({ entry: entry, path: fullPath(entry.name), scope: listScope, priv: false });
        });
        tbody.textContent = "";
        table.hidden = rows.length === 0;
        emptyEl.hidden = rows.length !== 0;
        rows.forEach(function (row) {
          tbody.appendChild(renderRow(row.entry, row.path, row.scope, row.priv));
        });
      } catch (err) {
        tbody.textContent = "";
        table.hidden = true;
        emptyEl.hidden = true;
        showMessage(err.message, "error");
      }
    }

    if (uploadForm) {
      uploadForm.addEventListener("submit", async function (ev) {
        ev.preventDefault();
        var input = uploadForm.querySelector('input[type="file"]');
        var btn = uploadForm.querySelector('button[type="submit"]');
        if (!input || !input.files || input.files.length === 0) {
          showMessage("Bitte wähle mindestens eine Datei aus.", "error");
          return;
        }
        var fileCount = input.files.length;
        var formData = new FormData();
        for (var i = 0; i < input.files.length; i += 1) {
          formData.append("file", input.files[i], input.files[i].name);
        }
        if (btn) {
          btn.disabled = true;
        }
        showMessage("Lade hoch …", "");
        try {
          var res = await api(
            "/api/upload?scope=" + encodeURIComponent(listScope) + "&path=" + encodeURIComponent(listPath),
            { method: "POST", formData: formData }
          );
          var count = res && typeof res.count === "number" ? res.count : fileCount;
          showMessage(count === 1 ? "Die Datei wurde hochgeladen." : count + " Dateien wurden hochgeladen.", "ok");
          uploadForm.reset();
          if (btn) {
            btn.disabled = false;
          }
          await load();
        } catch (err) {
          showMessage(err.message, "error");
          if (btn) {
            btn.disabled = false;
          }
        }
      });
    }

    if (newFolderBtn) {
      newFolderBtn.addEventListener("click", async function () {
        var raw = window.prompt("Name für den neuen Ordner:");
        if (raw === null) {
          return;
        }
        var name = raw.trim();
        if (!name) {
          showMessage("Bitte gib einen Namen für den Ordner ein.", "error");
          return;
        }
        newFolderBtn.disabled = true;
        try {
          await api("/api/mkdir", {
            method: "POST",
            body: { scope: listScope, path: listPath, name: name }
          });
          showMessage("Der Ordner wurde angelegt.", "ok");
          newFolderBtn.disabled = false;
          await load();
        } catch (err) {
          showMessage(err.message, "error");
          newFolderBtn.disabled = false;
        }
      });
    }

    renderBreadcrumb();
    load();
  }

  setupLogout();

  if (page === "login") {
    initLogin();
  } else if (page === "files") {
    initFiles();
  }
})();
