-- source: run a SQL file on the current connection without opening it
-- (A30). The file is read statement by statement, so dumps of any size
-- run with little memory; the first error stops it, F8 stops it between
-- statements and cancels the running one. Successful statements are
-- counted, not logged one by one, and none is written to the history;
-- a summary closes the run. confirm_writes asks once for the file.

local USAGE = "source [file]"

dbcc.command{
  name  = "source",
  usage = USAGE,
  help  = "Run a SQL file on the current connection without loading it into the editor (any size, streamed). " ..
          "Stops at the first error; F8 stops it. Without a file it is chosen in the file dialog; " ..
          "edit file:path opens a file in the editor instead",
  args  = { "file?" },
  run = function(ctx, args)
    local path = args[1]
    if not path then
      if not ctx.ui then error("a file is required without UI; usage: " .. USAGE, 0) end
      path = ctx:open_file{ title = "Run SQL file", extensions = { "sql", "txt" } }
      if not path then return ctx:message("source cancelled") end
    end
    ctx:run_file(path)
  end,
}
