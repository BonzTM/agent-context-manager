# Upgrade from acm 1.4 or earlier

This procedure upgrades an installation that already has databases. If you have no
`.acm/` directory yet, follow the [quick start](../README.md#quick-start) instead.

WARNING: Do the steps in this order. After step 7, acm 1.4 and earlier cannot
capture into the database. After step 8, the removed text cannot be restored.

| Step | Why it is here |
|---|---|
| 1. Stop all agents | A hook can lose a message while the database is locked |
| 2. List and copy the databases | The copies are the only complete way back. All later steps use the list |
| 3. Replace every acm | An old copy fails after step 7 |
| 4. Install the hooks | The new version needs hooks that the old one did not register |
| 5. Define the loop | Steps 6 to 11 must reach every database |
| 6. Rehome | It copies text and leaves the old bytes in the source, so it runs before the scrub |
| 7. Upgrade the storage | It frees many pages. The scrub returns them to the disk, so one `VACUUM` is enough |
| 8. Scrub | It cleans every table, free page and offloaded file that steps 6 and 7 leave |
| 9. Prune (optional) | Its backup is a full copy. After the scrub, that copy is clean |
| 10. Upgrade the summaries (optional) | A model must receive only scrubbed text, and no work is spent on pruned history |
| 11. Verify | |
| 12. Restart the agents, trust the Codex hooks | |
| 13. Delete the old copies, rotate credentials | |

Two more reasons put the scrub after the rehome:

- **Policy.** Text that `acm rehome` moves is not filtered again. A later scrub
  applies the policy of the project that now owns the text.
- **Conflicts.** `acm rehome` refuses a message that differs between two databases.
  A scrub of only one of them creates such a difference.

## Before you start

- **Disk space.** Have free space of three times the size of all `.acm/`
  directories. The copy of step 2 needs one time that size. `acm scrub --apply`
  and `--reclaim` each require twice the live size of one database.
- **Time.** On a synthetic 390 MB database on a RAM disk, step 7 took 22 seconds
  and step 8 took 7 seconds. A real disk is slower.
- **Shell.** The commands are for Bash on Linux and macOS. The `acm` commands are
  the same on Windows.

The maintenance commands in this document print counts, sizes, IDs and paths. They
do not print message text.

## 1. Stop all agents

1. Close every Claude Code, Codex, OpenCode and Antigravity session, also in
   editors and desktop applications.
2. Stop scheduled jobs that start an agent.
3. Keep them closed until step 12.

`acm` has no daemon. When no agent runs, nothing writes to the databases.
`acm scrub --apply` and `--reclaim` refuse to run for 5 minutes after the last
captured message. An idle agent cannot be detected.

## 2. List and copy the databases

WARNING: The copies hold everything that the databases hold, including secrets.
Store them on an encrypted disk. Delete them in step 13.

1. Create a work directory and the list functions. Run all commands of this document
   in the same shell.

   ```sh
   unset ACM_DB CLAUDE_PROJECT_DIR
   work="$HOME/acm-upgrade"
   (umask 077; mkdir "$work"; : > "$work/extra.txt")

   list_dbs() {
     { find "$HOME" -type f -path '*/.acm/acm.db' -not -path "$work/*" 2>/dev/null
       cat "$work/extra.txt"; } | sort -u
   }
   ```

2. Add each database outside `$HOME`, and each path that you used with `ACM_DB` or
   `--db`, to `$work/extra.txt`. Write one absolute path on each line.
3. Find the databases that acm 1.4 misplaced. For a project whose path contains `#`,
   `?` or `%`, it opened another file: `/src/c#app/.acm/acm.db` became `/src/c`. This
   command adds those files to the list:

   ```sh
   find "$HOME" -type d -name .acm -path '*[#?%]*' -not -path "$work/*" 2>/dev/null |
   while IFS= read -r dir; do
     old="$dir/acm.db"; old="${old%%[#?]*}"; old="$(printf '%b' "${old//%/\\x}")"
     if [ -f "$old" ] && [ "$(head -c 15 "$old")" = "SQLite format 3" ]; then echo "$old"; fi
   done >> "$work/extra.txt"
   ```

4. Copy every database with its offloaded files. An `acm backup` does not contain
   `.acm/files`.

   ```sh
   list_dbs > "$work/before.txt"
   cat "$work/before.txt"
   while IFS= read -r db; do
     dir="$(dirname "$db")"
     to="$work/copy$dir"
     if [ "$(basename "$dir")" = .acm ]; then
       mkdir -p "$(dirname "$to")" && cp -a "$dir" "$to" || echo "NOT COPIED: $dir"
     else
       mkdir -p "$to"
       for file in "$db" "$db-wal" "$db-shm"; do
         [ ! -e "$file" ] || cp -a "$file" "$to/" || echo "NOT COPIED: $file"
       done
     fi
   done < "$work/before.txt"
   ```

Make sure that no line says `NOT COPIED`. For a database outside a `.acm/`
directory, also copy the `files` directory next to it, if acm created one.

## 3. Replace every copy of acm

```sh
type -a acm
```

1. Replace each file in the list. Do not forget `~/go/bin` and `/usr/local/bin`.
2. Replace the copies for other users, containers and remote machines that use the
   same databases.
3. Run `acm version`.

A desktop application can have another `PATH` than your shell. A second, older copy
fails after step 7 with `no such table: messages_fts`, and its messages are lost.

## 4. Install the hooks of the new version

Run the command for each agent that you use:

```sh
acm init claude-code --global
acm init codex --global
acm init opencode --global
acm init antigravity --global
```

| Agent | What the command adds to a 1.4 installation |
|---|---|
| Claude Code | `PostToolUseFailure`, `SubagentStop`, `PreCompact`, `PostCompact`, `SessionStart` |
| Codex | `SubagentStop`, `PreCompact`, `PostCompact`, `SessionStart` |
| OpenCode | The new plugin file |
| Antigravity | No hook. Only the instructions change |

If you installed acm for one project without `--global`, run `acm init <agent>` in
that project and merge the new snippets by hand. If you copied the OpenCode plugin
into a repository, copy the new file again.

## 5. Define the loop

This function runs one command on every database of the list. A failure does not stop
the loop, and the last line counts the failures.

```sh
each_db() {
  local db failed=0
  list_dbs > "$work/now.txt"
  while IFS= read -r db <&3; do
    printf '\n== %s\n' "$db"
    acm --log-level error --db "$db" "$@" || failed=$((failed + 1))
  done 3< "$work/now.txt"
  printf '\nfailed=%d\n' "$failed"
}
```

With `--db`, `acm` reads only the `.acm-policy.toml` next to that `.acm/` directory.
If a project depends on a policy file in a parent directory, run the command in the
project instead, without `--db`.

## 6. Rehome

Releases up to 1.4.0 gave each linked worktree its own database, and could pool
several projects in one. See
[Repairing mixed or stranded databases](configuration.md#repairing-mixed-or-stranded-databases).

WARNING: `--apply` removes the moved conversations from the source database.

1. Preview:

   ```sh
   each_db rehome
   ```

2. Read the `unresolved` lines. Each one names a directory that no longer exists
   and has no certain project. Its conversations stay where they are.
3. Assign such a directory if you know the project:

   ```sh
   each_db rehome --map /old/app-worktrees="$HOME/git/app"
   ```

   `unused map` means that a database has no conversation from that directory. That
   is normal in this loop.
4. Apply, with the same `--map` flags:

   ```sh
   each_db rehome --apply --map /old/app-worktrees="$HOME/git/app"
   ```

5. Run the preview again. `movable=0` means that a database is finished.
6. A project can have databases only in its worktrees. Run `acm rehome` once in such a
   project, without `--db`. It also takes conversations that recorded no directory.

The command warns that the source still holds the moved text. Step 8 removes it.
`kept_files` counts recorded files that are not acm's own offloaded files. `acm` leaves
them in place, and you decide what to do with them. A project whose path contains `#`,
`?` or `%` is an exception: its files were already in the right place, are counted as
kept, and need no action.

If the command reports `conflicts`, do not repeat it yet. Finish step 8, and then
run step 6 again. A conflict that a scrub of only one side caused is then gone.
Another conflict needs your decision; both copies stay.

## 7. Upgrade the storage

WARNING: After this step, acm 1.4 and earlier can no longer capture, search or make
a backup of the database. There is no command that converts it back.

```sh
each_db storage upgrade
```

You can interrupt the command and run it again. Do not add `--reclaim` here,
because step 8 rewrites the file anyway.

If you skip step 8, run `each_db storage upgrade --reclaim` instead.

## 8. Scrub

WARNING: `acm scrub --apply` cannot be undone. It makes no backup.

1. Preview. The output has counts for each table and class:

   ```sh
   each_db scrub
   ```

2. If a count looks wrong, add the false positive to `allow_values` in the
   [policy](security-and-privacy.md#project-policy) of that project. Then repeat the
   preview.
3. Wait until 5 minutes have passed since the last captured message.
4. Apply:

   ```sh
   each_db scrub --apply
   ```

5. If a database is refused because another process uses it, or because messages keep
   arriving, close that process and run the command again. Each run checks every row and
   file from the start. Clean rows are not written again.
6. Preview again. Every database must report `matched=0`.

Run `--apply` also for a database with `matched=0`. It erases the free pages that
steps 6 and 7 left, and it returns the space to the disk.

A project with `redact = false` is refused with an error, because it has no rules to
apply. For such a project, run `acm storage upgrade --reclaim`.

A scrub changes only the database and the offloaded files that acm wrote. A warning
that files `were not checked` means that acm did not write them. Check those files
yourself: they can hold a secret too.

## 9. Prune (optional)

WARNING: `acm prune --apply` deletes conversations. In 1.4, a conversation with an
unexpanded summary was kept. Now every unpinned conversation that was inactive for
30 days is eligible.

```sh
each_db prune --older-than 4320h                # preview, 180 days
each_db prune --older-than 4320h --apply
each_db storage upgrade --reclaim               # returns the freed space
```

Protect a conversation with `acm pin <conversation-id>` before you apply. Use
`--require-expanded` to keep also every conversation with a never-expanded summary.
Each apply writes a full `pre-prune-*.db` to `.acm/backups`. `kept_files` has the same
meaning as in step 6.

## 10. Upgrade the summaries (optional)

```sh
each_db compact --upgrade                       # offline
```

WARNING: The next command sends stored conversation text to the model provider of
that agent. Run it only after step 8.

```sh
each_db compact --upgrade --summarizer claude --max-upgrades 50
```

The offline command replaces a summary only if its text proves that acm made it. It
counts the others as `skipped`, because a model may have written them. Only a model
replaces those. `remaining` counts what the chosen summarizer can still upgrade. The
command stops when the model fails three times in a row. Repeat it later.

These commands add assistant text that an earlier version missed:

```sh
each_db backfill                                # preview
each_db backfill --apply
```

Run them after step 9, because a conversation that receives text counts as active.

## 11. Verify

```sh
each_db doctor
```

- `status: ok` and `storage: upgraded` must appear for every database.
- `finding:` names a problem and the command that repairs it.
- A Codex or Antigravity finding about prompts without assistant capture is about
  old history. `acm backfill --apply` repairs it if the transcript still exists.
- The Codex trust warning stays until step 12.

## 12. Restart the agents

1. Start `codex`, enter `/hooks`, and trust the acm hooks. Codex skips each new or
   changed hook until you do that.
2. Restart Claude Code, OpenCode and Antigravity.
3. Send one prompt in each agent.
4. Run `acm doctor` in that project. It warns about hooks that failed.

## 13. Remove the old copies and rotate credentials

WARNING: A scrub does not make a credential safe again. Rotate every credential that
was stored, also when its text is gone.

1. Rotate each credential that an agent could have seen. The scrub reports classes
   and counts, not names, so go through the services that you used.
2. List the old snapshots. They were not scrubbed:

   ```sh
   find "$HOME" -type f -path '*/.acm/backups/*' ! -newer "$work/before.txt"
   ```

3. Delete the ones that you do not need.
4. When you are sure that you do not need a rollback, delete `$work`.
5. Delete snapshots of these files in your backup system, or let them expire.

Until you do that, these copies still hold the old secrets:

- `$work/copy`, the copy of step 2;
- every file in `.acm/backups` that is older than the scrub;
- the transcripts of the host, for example in `~/.claude` and `~/.codex`. `acm` never
  changes them;
- snapshots and backups of the disk.

A `pre-prune-*.db` of step 9 is a copy of the scrubbed database.

An emptied source database stays in its place. When `acm --db <path> stats` reports
0 conversations, you can delete it. Look into its `.acm/` directory first: it can hold
your own files or old snapshots.

Deletion does not overwrite a file. `acm rehome` also only deletes the offloaded
files that it moved. Filesystem snapshots, copy-on-write filesystems and SSDs can
keep old blocks.

## Roll back

| After step | Way back |
|---|---|
| 3 to 5 | Reinstall the old acm. It can use a database that the new version only opened, except one without messages, which gets the new layout at once. It ignores the new hook events. |
| 6 | Restore the copies of step 2. No command reverses a rehome. |
| 7 | Restore the copies of step 2. |
| 8 | Restore the copies of step 2. The secrets come back too. |
| 9 | With the new acm, restore the `pre-prune-*.db` as in [Session lifecycle](session-lifecycle.md#retention-pruning). It has no offloaded files. |
| 10 | Restore the copies of step 2, or keep the new summaries. The original messages never change. |

To restore the copies of step 2:

1. Stop all agents.
2. Install the old acm in every place of step 3.
3. Restore all databases, because step 6 moved data between them. The present state
   moves to `$work/replaced`:

   ```sh
   list_dbs > "$work/now.txt"
   sort -u "$work/before.txt" "$work/now.txt" | while IFS= read -r db; do
     dir="$(dirname "$db")"
     if [ "$(basename "$dir")" = .acm ]; then
       set -- "$dir"
     else
       set -- "$db" "$db-wal" "$db-shm"
     fi
     for item in "$@"; do
       mkdir -p "$(dirname "$work/replaced$item")"
       [ ! -e "$item" ] || mv "$item" "$work/replaced$item"
       [ ! -e "$work/copy$item" ] || cp -a "$work/copy$item" "$item"
     done
   done
   ```

4. Run the old `acm init opencode --global`. It writes the old plugin back.

These things cannot be rolled back:

- messages captured after step 2, which are not in the copy;
- text that the scrub removed, if you have deleted the copy;
- text that a model provider received in step 10.
