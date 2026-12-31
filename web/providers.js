(function () {
  "use strict";
  var match = location.pathname.match(/^(.*\/xtream)(?:\/provider\/([^/]+))?/);
  if (!match) return;
  var root = match[1], active = match[2] || "default", data;
  var picker = document.getElementById("providerPicker");
  var manage = document.getElementById("manageProviders");
  var dialog = document.getElementById("providerDialog");
  var form = document.getElementById("providerForm");
  var rows = document.getElementById("providerRows");
  var note = document.getElementById("providerNote");
  var save = document.getElementById("providerSave");
  async function request(body) {
    var response = await fetch(root + "/api/providers", {
      method: body ? "POST" : "GET", credentials: "same-origin",
      headers: { "Accept": "application/json", "Content-Type": "application/json", "X-Xtream-Providers": "1" },
      body: body ? JSON.stringify(body) : undefined
    });
    var result = await response.json();
    if (!response.ok) throw new Error(result.error || "Couldn't load providers.");
    return result;
  }
  function navigate(id) { location.assign(root + (id === "default" ? "" : "/provider/" + encodeURIComponent(id) + "/") + location.hash); }
  function reset() {
    form.reset(); form.elements.id.value = "";
    document.getElementById("providerFormTitle").textContent = "Add provider";
  }
  function render() {
    picker.replaceChildren(); rows.replaceChildren();
    data.providers.forEach(function (provider) {
      var option = document.createElement("option"); option.value = provider.id; option.textContent = provider.name;
      picker.appendChild(option);
      if (!data.admin) return;
      var row = document.createElement("div"); row.className = "provider-row";
      var name = document.createElement("strong"); name.textContent = provider.name; row.appendChild(name);
      if (provider.id === "default") {
        var help = document.createElement("span"); help.textContent = "Managed in Admin → Plugins → Settings"; row.appendChild(help);
      } else {
        var edit = document.createElement("button"); edit.type = "button"; edit.className = "btn sm"; edit.textContent = "Edit " + provider.name;
        edit.onclick = function () {
          reset(); ["id", "name", "server", "username", "user_agent"].forEach(function (key) { form.elements[key].value = provider[key] || ""; });
          document.getElementById("providerFormTitle").textContent = "Edit provider";
          form.elements.name.focus();
        };
        row.appendChild(edit);
        var remove = document.createElement("button"); remove.type = "button"; remove.className = "btn sm"; remove.textContent = "Remove " + provider.name;
        remove.onclick = async function () {
          if (!confirm("Remove " + provider.name + "? Users will no longer be able to open this provider.")) return;
          remove.disabled = true; note.textContent = "Removing provider…";
          try {
            await request({ id: provider.id, delete: true });
            if (active === provider.id) { navigate("default"); return; }
            await load(); reset(); note.textContent = "Provider removed.";
          } catch (error) { note.textContent = error.message; }
          finally { remove.disabled = false; }
        };
        row.appendChild(remove);
      }
      rows.appendChild(row);
    });
    picker.value = active;
    picker.hidden = data.providers.length < 2;
    manage.hidden = !data.admin;
    save.disabled = !data.storage;
    if (!data.storage && data.admin) note.textContent = "Update Silo to support encrypted plugin state before adding providers.";
  }
  async function load() { data = await request(); render(); }
  picker.onchange = function () { navigate(picker.value); };
  manage.onclick = function () { reset(); note.textContent = "Your existing Sharing panel controls access to every provider."; dialog.showModal(); form.elements.name.focus(); };
  document.getElementById("providerDone").onclick = function () { dialog.close(); };
  document.getElementById("providerNew").onclick = reset;
  form.onsubmit = async function (event) {
    event.preventDefault(); save.disabled = true; note.textContent = "Saving provider…";
    var body = {};
    ["id", "name", "server", "username", "password", "user_agent"].forEach(function (key) { body[key] = form.elements[key].value; });
    try {
      await request(body); form.elements.password.value = ""; await load(); reset(); note.textContent = "Provider saved. Choose it from the Provider menu to test the connection.";
    } catch (error) { note.textContent = error.message; }
    finally { save.disabled = !(data && data.storage); }
  };
  load().catch(function (error) { note.textContent = error.message; });
})();
