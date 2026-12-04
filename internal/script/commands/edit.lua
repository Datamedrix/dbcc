-- edit: open the source of a view, procedure, function, trigger or event
-- as a runnable replace script in an editor tab (spec 9.1), or a text file
-- (SQL …) in an editor tab bound to it (A30): file:<path>, or without an
-- argument chosen in the file dialog. Ctrl+S saves a file tab.
local aliases = { proc = "procedure", func = "function", fn = "function", mview = "materialized view" }
local editable = { view = true, procedure = true, ["function"] = true, trigger = true, event = true,
  ["materialized view"] = true }

dbcc.command{
  name  = "edit",
  usage = "edit [-t kind] [object | file:path]",
  help  = "Open a view, procedure, function, trigger or event in an editor tab as a script that replaces it " ..
          "(Run all saves it). -t view|procedure|function|trigger|event. file:path opens a text file (SQL …) " ..
          "in an editor tab, Ctrl+S saves it; without an argument the file is chosen in the file dialog. " ..
          "Without UI the script or file is printed",
  args  = { "object?" },
  flags = { t = "string" },
  run = function(ctx, args, flags)
    local target = args[1]
    if not target then
      if not ctx.ui then error("an object or file:path is required without UI; usage: edit [-t kind] [object | file:path]", 0) end
      local path = ctx:open_file{ title = "Open in editor", extensions = { "sql", "txt" } }
      if not path then return ctx:message("edit cancelled") end
      ctx:edit_file(path)
      return
    end
    if target:sub(1, 5) == "file:" then
      if flags.t then error("-t is not available for files", 0) end
      ctx:edit_file(target)
      return
    end
    local kind = flags.t and (aliases[flags.t] or flags.t)
    local obj
    if kind then
      obj = ctx:resolve(target, kind)
    else
      obj = ctx:resolve(target, { "view", "procedure", "function", "trigger", "event", "materialized view" })
    end
    if not editable[obj.kind] then
      error(obj.name .. " is a " .. obj.kind .. "; edit opens views, procedures, functions, triggers and events", 0)
    end
    local script = ctx:replace_script(obj, obj.kind)
    ctx:editor_open(obj.name, script, { object = obj })
  end,
}
