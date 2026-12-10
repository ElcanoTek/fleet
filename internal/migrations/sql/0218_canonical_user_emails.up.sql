-- 0218: a chat's rows name its person by the account's key, as the account
-- itself is keyed (identity.NormalizeEmail: trimmed, lower-cased).
--
-- A webhook trigger's chat was created under its notify_user exactly as the
-- bundle wrote it, and every row its turns wrote carried that form. So a
-- notify_user of "Alice@Example.com" gave the alice@example.com account a
-- second owner no account reaches: the chat was missing from her list, its
-- spend was a second row on Analytics and escaped her user budgets, and its
-- patrols and cards were not hers. fleet now keys the trigger's
-- user on the way in; this rewrites what was stored before.
--
-- A chat is handed to an account only when that account already existed when
-- the chat was created (core.users.created_at and conversations.created_at,
-- both Unix seconds). Deleting an account removes the chats stored under its
-- key (store.DeleteUser), so one stored in other capitals outlived it; a later
-- account under the same email must not receive it (#563). A chat older than
-- every account with its key, or whose key names no account, keeps its form.
-- The rows in a chat that name its owner (schedules, queued messages,
-- approval cards, auto-submit countdowns, memories, tool-call log, struggle
-- events) are rewritten with their chat, and only with it; a row naming
-- someone else, a memory of no chat or a schedule whose chat is gone keeps
-- its form. Spend rows (chat.turn_metrics) are rewritten whatever their chat:
-- they outlive the chat and the account by design and grant nothing, and the
-- usage report and the budgets already sum them under the account's key when
-- they read them (models.UsageBucketKey), so this only makes other readers
-- agree with those two.
--
-- Only a value made of printable ASCII (space to tilde, by code) is
-- rewritten. For such a value, trimming spaces and mapping A-Z onto a-z is
-- exactly what NormalizeEmail does, in any database locale (translate, not
-- lower(), which follows the locale: in a Turkish one, I lowercases to a
-- dotless i, U+0131). A value holding any other character is left as it is:
-- Postgres's lower() and Go's do not agree on every letter, and a look-alike
-- of an ASCII letter keeps its exact form (pgtext.EmailKey).
--
-- None of these columns is part of a unique key, so two rows cannot collide.
-- sched.budgets is not touched: a user budget is saved under the account's
-- email (budget.ResolvePrincipal), and one under another form is either from
-- before that check or a losing duplicate the identity merge quarantined on
-- purpose (docs/IDENTITY.md, "The merge").

UPDATE sched.chat_schedules
   SET user_email = translate(btrim(sched.chat_schedules.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
  FROM chat.conversations c, core.users u
 WHERE c.id = sched.chat_schedules.conversation_id
   AND u.email = translate(btrim(c.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
   AND u.created_at <= c.created_at
   AND c.user_email ~ '^[ -~]*$'
   AND sched.chat_schedules.user_email ~ '^[ -~]*$'
   AND translate(btrim(sched.chat_schedules.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = u.email
   AND sched.chat_schedules.user_email <> u.email;

UPDATE chat.chat_input_queue
   SET user_email = translate(btrim(chat.chat_input_queue.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
  FROM chat.conversations c, core.users u
 WHERE c.id = chat.chat_input_queue.conversation_id
   AND u.email = translate(btrim(c.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
   AND u.created_at <= c.created_at
   AND c.user_email ~ '^[ -~]*$'
   AND chat.chat_input_queue.user_email ~ '^[ -~]*$'
   AND translate(btrim(chat.chat_input_queue.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = u.email
   AND chat.chat_input_queue.user_email <> u.email;

UPDATE chat.approvals
   SET user_email = translate(btrim(chat.approvals.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
  FROM chat.conversations c, core.users u
 WHERE c.id = chat.approvals.conversation_id
   AND u.email = translate(btrim(c.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
   AND u.created_at <= c.created_at
   AND c.user_email ~ '^[ -~]*$'
   AND chat.approvals.user_email ~ '^[ -~]*$'
   AND translate(btrim(chat.approvals.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = u.email
   AND chat.approvals.user_email <> u.email;

UPDATE chat.ui_autosubmits
   SET user_email = translate(btrim(chat.ui_autosubmits.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
  FROM chat.conversations c, core.users u
 WHERE c.id = chat.ui_autosubmits.conversation_id
   AND u.email = translate(btrim(c.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
   AND u.created_at <= c.created_at
   AND c.user_email ~ '^[ -~]*$'
   AND chat.ui_autosubmits.user_email ~ '^[ -~]*$'
   AND translate(btrim(chat.ui_autosubmits.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = u.email
   AND chat.ui_autosubmits.user_email <> u.email;

UPDATE chat.memories
   SET user_email = translate(btrim(chat.memories.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
  FROM chat.conversations c, core.users u
 WHERE c.id = chat.memories.conversation_id
   AND u.email = translate(btrim(c.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
   AND u.created_at <= c.created_at
   AND c.user_email ~ '^[ -~]*$'
   AND chat.memories.user_email ~ '^[ -~]*$'
   AND translate(btrim(chat.memories.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = u.email
   AND chat.memories.user_email <> u.email;

UPDATE chat.tool_call_log
   SET user_email = translate(btrim(chat.tool_call_log.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
  FROM chat.conversations c, core.users u
 WHERE c.id = chat.tool_call_log.conversation_id
   AND u.email = translate(btrim(c.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
   AND u.created_at <= c.created_at
   AND c.user_email ~ '^[ -~]*$'
   AND chat.tool_call_log.user_email ~ '^[ -~]*$'
   AND translate(btrim(chat.tool_call_log.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = u.email
   AND chat.tool_call_log.user_email <> u.email;

UPDATE chat.escalation_events
   SET user_email = translate(btrim(chat.escalation_events.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
  FROM chat.conversations c, core.users u
 WHERE c.id = chat.escalation_events.conversation_id
   AND u.email = translate(btrim(c.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
   AND u.created_at <= c.created_at
   AND c.user_email ~ '^[ -~]*$'
   AND chat.escalation_events.user_email ~ '^[ -~]*$'
   AND translate(btrim(chat.escalation_events.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = u.email
   AND chat.escalation_events.user_email <> u.email;

UPDATE chat.conversations
   SET user_email = translate(btrim(chat.conversations.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
  FROM core.users u
 WHERE u.email = translate(btrim(chat.conversations.user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
   AND u.created_at <= chat.conversations.created_at
   AND chat.conversations.user_email ~ '^[ -~]*$'
   AND chat.conversations.user_email <> u.email;

UPDATE chat.turn_metrics
   SET user_email = translate(btrim(user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
 WHERE user_email ~ '^[ -~]*$'
   AND user_email <> translate(btrim(user_email), 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz');
