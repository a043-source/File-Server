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

  function initSetup() {
    var form = document.querySelector('form[data-form="setup"]');
    if (!form) {
      return;
    }
    form.addEventListener("submit", async function (ev) {
      ev.preventDefault();
      var username = form.elements.username.value;
      var password = form.elements.password.value;
      var password2 = form.elements.password2.value;
      if (password !== password2) {
        showMessage("Die beiden Passwörter sind nicht gleich.", "error");
        return;
      }
      var btn = form.querySelector('button[type="submit"]');
      if (btn) {
        btn.disabled = true;
      }
      try {
        await api("/api/setup", { method: "POST", body: { username: username, password: password } });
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
        open.href = filesUrl(entryPath);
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

    function renderMyFolder(entries) {
      var list = document.querySelector("[data-my-files]");
      if (!list) {
        return;
      }
      var empty = document.querySelector("[data-my-empty]");
      list.textContent = "";
      if (empty) {
        empty.hidden = entries.length !== 0;
      }
      list.hidden = entries.length === 0;
      entries.forEach(function (entry) {
        var li = document.createElement("li");
        var link = document.createElement("a");
        link.className = "entry-name";
        link.href = downloadUrl(entry.name, myFolder);
        link.setAttribute("download", entry.name);
        var kind = document.createElement("span");
        kind.className = "entry-kind";
        kind.textContent = entry.is_dir ? "Ordner" : "Datei";
        var nameText = document.createElement("span");
        nameText.textContent = entry.name + (entry.is_dir ? "/" : "");
        link.appendChild(kind);
        link.appendChild(nameText);
        li.appendChild(link);
        var meta = document.createElement("span");
        meta.className = "entry-meta";
        meta.textContent = entry.is_dir ? "" : formatSize(entry.size);
        li.appendChild(meta);
        li.appendChild(makeActions(entry, entry.name, myFolder, { noOpen: true, noEdit: true }));
        list.appendChild(li);
      });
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

    function renderEntries(entries) {
      tbody.textContent = "";
      table.hidden = entries.length === 0;
      emptyEl.hidden = entries.length !== 0;

      entries.forEach(function (entry) {
        var entryPath = fullPath(entry.name);
        var tr = document.createElement("tr");

        var nameTd = document.createElement("td");
        var nameLink = document.createElement("a");
        nameLink.className = "entry-name";
        if (entry.is_dir) {
          nameLink.href = filesUrl(entryPath);
        } else {
          nameLink.href = downloadUrl(entryPath, listScope);
          nameLink.setAttribute("download", entry.name);
        }
        var kind = document.createElement("span");
        kind.className = "entry-kind";
        kind.textContent = entry.is_dir ? "Ordner" : "Datei";
        var nameText = document.createElement("span");
        nameText.textContent = entry.name + (entry.is_dir ? "/" : "");
        nameLink.appendChild(kind);
        nameLink.appendChild(nameText);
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
        actionsTd.appendChild(makeActions(entry, entryPath, scope, {}));
        tr.appendChild(actionsTd);
        tbody.appendChild(tr);
      });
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
        var url = "/api/files?scope=" + encodeURIComponent(listScope) + "&path=" + encodeURIComponent(listPath);
        var entries = await api(url);
        if (!Array.isArray(entries)) {
          throw new Error("Die Dateiliste konnte nicht gelesen werden.");
        }
        renderEntries(entries);
        if (myFolder) {
          try {
            var mine = await api("/api/files?scope=" + encodeURIComponent(myFolder) + "&path=");
            renderMyFolder(Array.isArray(mine) ? mine : []);
          } catch (err) {
            if (err && err.status === 403) {
              // Admin darf fremde private Ordner nicht sehen.
              renderMyFolder([]);
            } else {
              showMessage(err.message, "error");
            }
          }
        }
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

  function initAdmin() {
    var usersBody = document.querySelector("[data-users]");
    if (!usersBody) {
      return;
    }
    var usersTable = usersBody.closest("table");
    var usersEmpty = document.querySelector("[data-users-empty]");
    var keptBody = document.querySelector("[data-kept]");
    var keptTable = keptBody ? keptBody.closest("table") : null;
    var keptEmpty = document.querySelector("[data-kept-empty]");
    var select = document.querySelector("[data-user-select]");
    var currentUser = document.body.dataset.username || "";
    var createForm = document.querySelector('form[data-form="create-user"]');
    var pwForm = document.querySelector('form[data-form="set-password"]');

    function roleLabel(role) {
      return role === "admin" ? "Administrator" : "Benutzer";
    }

    function renderUsers(users) {
      usersBody.textContent = "";
      if (usersTable) {
        usersTable.hidden = users.length === 0;
      }
      if (usersEmpty) {
        usersEmpty.hidden = users.length !== 0;
      }

      users.forEach(function (user) {
        var tr = document.createElement("tr");

        var nameTd = document.createElement("td");
        nameTd.textContent = user.username;
        tr.appendChild(nameTd);

        var roleTd = document.createElement("td");
        roleTd.textContent = roleLabel(user.role);
        tr.appendChild(roleTd);

        var privateTd = document.createElement("td");
        if (user.private_size === null || user.private_size === undefined) {
          privateTd.textContent = "ausgeblendet";
        } else {
          var sizeSpan = document.createElement("span");
          sizeSpan.textContent = formatSize(user.private_size);
          privateTd.appendChild(sizeSpan);
          if (user.private_exists !== false) {
            privateTd.appendChild(document.createTextNode(" "));
            var open = document.createElement("a");
            open.className = "button small";
            open.href = "/files?scope=" + encodeURIComponent("user:" + user.username);
            open.textContent = "Öffnen";
            privateTd.appendChild(open);
          }
        }
        tr.appendChild(privateTd);

        var actionsTd = document.createElement("td");
        actionsTd.className = "actions";

        var optionLabel = document.createElement("label");
        optionLabel.className = "inline-option";
        var checkbox = document.createElement("input");
        checkbox.type = "checkbox";
        checkbox.id = "delete-folder-" + user.username;
        var optionText = document.createElement("span");
        optionText.textContent = "privaten Ordner mitlöschen";
        optionLabel.appendChild(checkbox);
        optionLabel.appendChild(optionText);
        actionsTd.appendChild(optionLabel);

        var delBtn = document.createElement("button");
        delBtn.type = "button";
        delBtn.className = "button danger small";
        delBtn.textContent = "Löschen";
        delBtn.addEventListener("click", async function () {
          var extra = checkbox.checked
            ? " Der private Ordner wird mitgelöscht."
            : " Der private Ordner wird aufbewahrt.";
          if (!window.confirm('"' + user.username + '" wirklich löschen?' + extra)) {
            return;
          }
          delBtn.disabled = true;
          try {
            await api("/api/admin/users/delete", {
              method: "POST",
              body: { username: user.username, delete_folder: checkbox.checked }
            });
            if (user.username === currentUser) {
              window.location.assign("/");
              return;
            }
            showMessage('Der Benutzer "' + user.username + '" wurde gelöscht.', "ok");
            delBtn.disabled = false;
            await load();
          } catch (err) {
            showMessage(err.message, "error");
            delBtn.disabled = false;
          }
        });
        actionsTd.appendChild(delBtn);
        tr.appendChild(actionsTd);
        usersBody.appendChild(tr);
      });
    }

    function renderKept(folders) {
      if (!keptBody) {
        return;
      }
      keptBody.textContent = "";
      if (keptTable) {
        keptTable.hidden = folders.length === 0;
      }
      if (keptEmpty) {
        keptEmpty.hidden = folders.length !== 0;
      }

      folders.forEach(function (folder) {
        var tr = document.createElement("tr");

        var nameTd = document.createElement("td");
        nameTd.textContent = folder.username;
        tr.appendChild(nameTd);

        var sizeTd = document.createElement("td");
        sizeTd.textContent = formatSize(folder.size);
        tr.appendChild(sizeTd);

        var actionsTd = document.createElement("td");
        actionsTd.className = "actions";

        var open = document.createElement("a");
        open.className = "button small";
        open.href = "/files?scope=" + encodeURIComponent("user:" + folder.username);
        open.textContent = "Öffnen";
        actionsTd.appendChild(open);

        var delBtn = document.createElement("button");
        delBtn.type = "button";
        delBtn.className = "button danger small";
        delBtn.textContent = "Endgültig löschen";
        delBtn.addEventListener("click", async function () {
          if (!window.confirm('"' + folder.username + '" endgültig löschen? Der gesamte Inhalt wird gelöscht.')) {
            return;
          }
          delBtn.disabled = true;
          try {
            await api("/api/admin/kept-folders/delete", {
              method: "POST",
              body: { username: folder.username }
            });
            showMessage('Der aufbewahrte Ordner "' + folder.username + '" wurde gelöscht.', "ok");
            delBtn.disabled = false;
            await load();
          } catch (err) {
            showMessage(err.message, "error");
            delBtn.disabled = false;
          }
        });
        actionsTd.appendChild(delBtn);
        tr.appendChild(actionsTd);
        keptBody.appendChild(tr);
      });
    }

    function fillUserSelect(users) {
      if (!select) {
        return;
      }
      var previous = select.value;
      select.textContent = "";
      users.forEach(function (user) {
        var opt = document.createElement("option");
        opt.value = user.username;
        opt.textContent = user.username + " (" + roleLabel(user.role) + ")";
        select.appendChild(opt);
      });
      if (previous && users.some(function (u) { return u.username === previous; })) {
        select.value = previous;
      }
    }

    async function load() {
      try {
        var data = await api("/api/admin/users");
        var users = data && Array.isArray(data.users) ? data.users : [];
        var kept = data && Array.isArray(data.kept_folders) ? data.kept_folders : [];
        fillUserSelect(users);
        renderUsers(users);
        renderKept(kept);
      } catch (err) {
        showMessage(err.message, "error");
      }
    }

    if (createForm) {
      createForm.addEventListener("submit", async function (ev) {
        ev.preventDefault();
        var btn = createForm.querySelector('button[type="submit"]');
        var username = createForm.elements.username.value;
        var password = createForm.elements.password.value;
        var role = createForm.elements.role.value;
        if (btn) {
          btn.disabled = true;
        }
        try {
          await api("/api/admin/users", {
            method: "POST",
            body: { username: username, password: password, role: role }
          });
          showMessage('Der Benutzer "' + username + '" wurde angelegt.', "ok");
          createForm.reset();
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

    if (pwForm) {
      pwForm.addEventListener("submit", async function (ev) {
        ev.preventDefault();
        var btn = pwForm.querySelector('button[type="submit"]');
        var username = pwForm.elements.username.value;
        var password = pwForm.elements.password.value;
        if (!username) {
          showMessage("Bitte wähle einen Benutzer aus.", "error");
          return;
        }
        if (btn) {
          btn.disabled = true;
        }
        try {
          await api("/api/admin/users/password", {
            method: "POST",
            body: { username: username, password: password }
          });
          pwForm.elements.password.value = "";
          if (btn) {
            btn.disabled = false;
          }
          if (username === currentUser) {
            showMessage("Das Passwort wurde gesetzt. Bitte melde dich neu an.", "ok");
            window.setTimeout(function () {
              window.location.assign("/");
            }, 600);
            return;
          }
          showMessage('Das Passwort für "' + username + '" wurde gesetzt.', "ok");
        } catch (err) {
          showMessage(err.message, "error");
          if (btn) {
            btn.disabled = false;
          }
        }
      });
    }

    load();
  }

  setupLogout();

  if (page === "login") {
    initLogin();
  } else if (page === "setup") {
    initSetup();
  } else if (page === "files") {
    initFiles();
  } else if (page === "admin") {
    initAdmin();
  }
})();
