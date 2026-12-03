# MCP tools

Generated with `make docs` (`gws-mcp tools` with all services, `TOOL_TIER=complete`, writes allowed).
Set `TOOL_TIER=core` or `extended` to list fewer tools, and `MCP_ALLOW_WRITE=false` to hide the ones that change data.

### gmail (25 tools)

| Tool | Kind | Description |
| --- | --- | --- |
| `search` | read | Search the user's school Gmail and return matching emails as {results: [{id, title, url}]}, newest first. |
| `fetch` | read | Return the full text of one email by id (from search or search_emails) as {id, title, text, url, metadata}. |
| `search_emails` | read | Search or list the user's school email, newest first, with sender, date, subject, snippet, read state, labels and attachments (attachment_id and filename). |
| `get_email` | read | Read one email in full: headers, labels, attachments (attachment_id, filename, type, size) and the plain-text body. |
| `get_emails` | read | Read up to 25 emails in one call (message_ids from search_emails), each like get_email with a shorter default body limit. |
| `get_thread` | read | Read a whole email conversation (thread), oldest first, with each message's attachments. |
| `get_attachment` | read | Download one email attachment from Gmail on demand and return what a model can read: the text of PDF, Word (.docx), text and CSV files, or the picture for PNG/JPEG/GIF/WebP images (MCP image content; scanned PDF pages are sent as images too; ChatGPT does not show these to the model). |
| `mailbox_status` | read | Show how much mail is stored, the newest and oldest message dates, when Gmail last synced, and the outgoing mail queue. |
| `list_outgoing` | read | List what was queued through this server (emails, replies, forwards, drafts, draft edits and mailbox changes), newest first, with status: pending (waiting, can be cancelled; send_after shows when scheduled mail goes out), claimed (Gmail is doing it now), done (sent; for draft types saved in Gmail's Drafts folder; for modify applied), failed, cancelled. |
| `list_labels` | read | List the mailbox's Gmail labels (user labels and system ones such as INBOX, STARRED, IMPORTANT, CATEGORY_PROMOTIONS) with how many stored emails carry each and how many of those are unread. |
| `list_drafts` | read | List the drafts in the user's Gmail Drafts folder, newest first: draft_id, recipients, subject, the start of the text, attachments, and whether it is a reply in an existing conversation. |
| `get_draft` | read | Read one draft from the Gmail Drafts folder in full (draft_id from list_drafts): recipients, subject, plain-text body and attachments. |
| `send_email` | write | Send a new plain-text email from the user's school Gmail account. |
| `reply_to_email` | write | Reply in the same Gmail conversation to a synced email (by message_id). |
| `forward_email` | write | Forward a synced email (by message_id) with its attachments to new recipients, optionally with a note above the forwarded message. |
| `create_draft` | write | Save an email as a draft in the Drafts folder of the user's school Gmail. |
| `update_draft` | write (destructive) | Change a draft in the Gmail Drafts folder (draft_id from list_drafts). |
| `send_draft` | write | Send a draft from the Gmail Drafts folder as it is (draft_id from list_drafts). |
| `delete_draft` | write (destructive) | Permanently delete a draft from the Gmail Drafts folder (draft_id from list_drafts). |
| `update_emails` | write (destructive) | Change emails in Gmail: mark read or unread, star, mark important, archive or move back to the inbox, add or remove labels, move to trash or restore from trash. |
| `cancel_email` | write | Stop anything queued through this server (action_id from send_email, reply_to_email, forward_email, create_draft, update_draft, send_draft, delete_draft, update_emails or list_outgoing) before Gmail performs it. |
| `list_gmail_filters` | read | List the Gmail filters (rules for incoming mail) with their criteria and actions; label IDs are shown with their names. |
| `manage_gmail_filter` | write (destructive) | Create, update, delete or apply a Gmail filter. |
| `manage_gmail_label` | write (destructive) | Create a Gmail label (nested labels use "Parent/Child" names), update one (rename, visibility, colors) or delete one (removes it from all mail; the mail stays). |
| `manage_vacation_responder` | write | Read (action get) or set (enable/disable) Gmail's vacation auto-reply. |

### drive (17 tools)

| Tool | Kind | Description |
| --- | --- | --- |
| `search_drive_files` | read | Search Google Drive (My Drive, files shared with the user and shared drives) for files and folders. |
| `get_drive_file_content` | read | Read a Google Drive file as text (shortcuts are followed). |
| `get_drive_file_download_url` | read | Get links to download a Drive file: for Google Docs, Sheets, Slides and Drawings an export link in the chosen format (Docs: pdf (default), docx, odt, rtf, txt, md, html, epub; Sheets: xlsx (default), pdf, csv, ods, tsv; Slides: pdf (default), pptx, odp, txt; Drawings: png (default), pdf, jpg, svg) plus every export format Google offers; for other files the direct download link. |
| `create_drive_file` | write | Create a new file in Google Drive (this changes the user's Drive; only use it when the user asked). |
| `create_drive_folder` | write | Create a folder in Google Drive (or in a shared drive folder). |
| `import_to_google_doc` | write | Create a Google Doc by importing Markdown, HTML, plain text, Word (.docx/.doc), RTF or ODT: Google Drive converts it, keeping headings, lists, bold, links and tables. |
| `import_to_google_sheets` | write | Create a Google Sheets spreadsheet by importing CSV, TSV, Excel (.xlsx/.xls) or ODS: Google Drive converts it, keeping sheets and values. |
| `import_to_google_slides` | write | Create a Google Slides presentation by importing PowerPoint (.pptx/.ppt) or ODP: Google Drive converts it, keeping slides, layouts, text and images. |
| `get_drive_shareable_link` | read | Get the view link (and download link) of a Drive file or folder with its current sharing: whether "anyone with the link" can open it and who has access (link_sharing "unknown" when this account cannot see the sharing settings: only people who can share a file see them). |
| `list_drive_items` | read | List the files and folders in a Google Drive folder (default: the top of My Drive), folders first and then most recently modified first unless order_by is given.With drive_id and no folder_id it lists the top of that shared drive. |
| `copy_drive_file` | write | Make a copy of a Drive file (e.g. |
| `update_drive_file` | write (destructive) | Change a Drive file's metadata and/or replace its content; only use it when the user asked. |
| `manage_drive_access` | write (destructive) | Share a Drive file or folder and manage who has access; only use it when the user asked, and confirm before sharing with people outside their organization. |
| `set_drive_file_permissions` | write (destructive) | Turn "anyone with the link" access to a Drive file or folder on (reader, commenter or writer) or off, and set whether editors may share it and whether viewers may copy, print or download it. |
| `get_drive_file_permissions` | read | Get a Drive file's details (owners, parent folders, size, created/modified times, trash state) and everyone who has access, with permission IDs, roles, expirations and inherited access, plus the sharing settings. |
| `check_drive_file_public_access` | read | Find a Drive file by its exact name and report whether "anyone with the link" can open it (needed e.g. |
| `delete_drive_file` | write (destructive) | Delete a Drive file or folder: by default it moves to the trash (restorable for 30 days with update_drive_file trashed=false). |

### docs (19 tools)

| Tool | Kind | Description |
| --- | --- | --- |
| `get_doc_content` | read | Read a Google Doc as readable text: headings (#), lists, checklists, tables (\| a \| b \|), links, chips, footnotes and non-empty headers/footers, for every tab (each under a tab marker) unless tab_id or the URL's ?tab= picks one. |
| `create_doc` | write | Create a new Google Doc, optionally with content and in a Drive folder. |
| `modify_doc_text` | write (destructive) | Insert, replace or format text in a Google Doc. |
| `search_docs` | read | Find Google Docs by name (or by their text with search_content=true) in Drive, including shared drives. |
| `list_docs_in_folder` | read | List the Google Docs directly inside a Drive folder (default My Drive root), newest first. |
| `find_and_replace_doc` | write (destructive) | Replace every occurrence of find_text with replace_text in a Google Doc: in every tab, or only in tab_id (default: the tab a document URL's ?tab= names; tab_id "" replaces in every tab even then). |
| `insert_doc_elements` | write (destructive) | Insert a structural element into a Google Doc at index (or at the end with end_of_segment=true): an empty table (rows x columns; to fill one use create_table_with_data), a list (each line of text becomes an item), a page break, or a horizontal rule (drawn as an empty paragraph with a bottom border, because the Docs API cannot insert a real horizontal line). |
| `update_paragraph_style` | write (destructive) | Apply paragraph formatting to every paragraph overlapping start_index..end_index: headings (heading_level or named_style_type), alignment, line spacing, indents, spacing, borders, shading, and lists (list_type UNORDERED/ORDERED/CHECKBOX with list_nesting_level, or NONE to remove bullets; changing the named style does not remove list membership). |
| `get_doc_as_markdown` | read | Read a Google Doc as Markdown (headings, bold/italic/strikethrough, code, links, nested and numbered lists, checklists, tables, images, footnotes; one # section per tab when it has several), with its comments placed inline as [^cN] footnotes at the commented text or in an appendix. |
| `export_doc_to_pdf` | write | Export a Google Doc as PDF and save the PDF as a new file in Drive (pdf_filename, default "<title>.pdf"; folder_id, default My Drive). |
| `list_document_comments` | read | List the open comments (and their replies) on a Google Doc. |
| `manage_document_comment` | write (destructive) | Create a comment on a Google Doc, reply to one, resolve or reopen it, edit it, or delete a comment or reply. |
| `insert_doc_image` | write | Insert an inline image into a Google Doc at index (or the end with end_of_segment=true). |
| `update_doc_headers_footers` | write (destructive) | Replace the text of a Google Doc's header or footer, creating the default one first when it does not exist. |
| `batch_update_doc` | write (destructive) | Apply several edits to a Google Doc in one atomic batch (all or nothing). |
| `inspect_doc_structure` | read | Show a Google Doc's structure with exact indices for editing: total_length (end of the body; insert at total_length - 1 to append), headings, tables (start index, rows, columns), section breaks, header/footer/footnote segment IDs, named ranges, tabs, empty paragraphs, and with detailed=true every body element with start/end index and a text preview. |
| `create_table_with_data` | write | Insert a table and fill it with table_data (rows of cell strings; shorter rows are padded) in one atomic edit. |
| `debug_table_structure` | read | Show one table of a Google Doc cell by cell: dimensions, each cell's range, insertion_index (where text typed into the cell goes) and current text. |
| `manage_doc_tab` | write (destructive) | Create a tab (title, optional index among its siblings and parent_tab_id), rename one, delete one (with its content and child tabs), or populate_from_markdown: render markdown_text into a tab, replacing its content (or appending with replace_existing=false). |

### sheets (16 tools)

| Tool | Kind | Description |
| --- | --- | --- |
| `create_spreadsheet` | write | Create a new Google Sheets spreadsheet, optionally with named tabs and in a Drive folder. |
| `read_sheet_values` | read | Read cell values from a Google Sheet as text: a header line with the column letters, then one line per row (sheet row number, then tab-separated cells; trailing empty cells dropped). |
| `modify_sheet_values` | write (destructive) | Change cells in a Google Sheet. |
| `list_spreadsheets` | read | List Google Sheets spreadsheets in Drive (newest modified first) with ID, name, modification time, owner and URL. |
| `get_spreadsheet_info` | read | Describe a spreadsheet: title, URL, locale, time zone, and every tab with its sheet ID, position, grid size, frozen rows/columns, hidden state, tab color, tables, charts and conditional format rules; plus named ranges. |
| `format_sheet_range` | write (destructive) | Format a range in a Google Sheet: background and text colors (#RRGGBB), number format (e.g. |
| `list_sheet_tables` | read | List the structured tables (Format > Convert to table) in a spreadsheet with table ID, name, tab, A1 range and columns. |
| `create_sheet` | write | Add a new tab (sheet) to a spreadsheet, or duplicate an existing tab (source_sheet_name), optionally into another spreadsheet (destination_spreadsheet_id). |
| `manage_sheet_tab` | write (destructive) | Change an existing tab: rename (new_name), delete (removes the tab and all its data), hide, unhide, reorder (new_index, zero-based), style (tab_color #RRGGBB or "none", show_gridlines), or duplicate (new_name, new_index optional). |
| `append_table_rows` | write | Append rows to the end of a structured table (from list_sheet_tables), extending the table. |
| `resize_sheet_dimensions` | write (destructive) | Change a tab's rows and columns in one call: set column widths / row heights in pixels, auto-fit them to their content, freeze rows/columns (0 unfreezes), hide or unhide, insert or delete rows and columns. |
| `move_sheet_rows` | write (destructive) | Move rows (1-based, inclusive) from one tab to below the last row with data on another tab of the same spreadsheet, like cut and paste: values, formulas and formatting move, and formulas elsewhere that refer to the moved cells follow them (a reference to a larger range around the rows, like SUM(C2:C50), stays on the source tab and no longer includes them). |
| `manage_conditional_formatting` | write (destructive) | List, add, update or delete conditional format rules on a tab. |
| `manage_named_range` | write (destructive) | List, create, update (rename or point at a new range) or delete named ranges in a spreadsheet. |
| `list_spreadsheet_comments` | read | List the open comments (and their replies) on a Google Sheet. |
| `manage_spreadsheet_comment` | write (destructive) | Create a comment on a Google Sheet, reply to one, resolve or reopen it, edit it, or delete a comment or reply. |

### slides (6 tools)

| Tool | Kind | Description |
| --- | --- | --- |
| `create_presentation` | write | Create a new, empty Google Slides presentation (one title slide) and return its ID and URL. |
| `get_presentation` | read | Read a Google Slides deck. |
| `batch_update_presentation` | write (destructive) | Apply Slides API batchUpdate requests to a deck (each request object holds exactly one request type such as createSlide, createShape, insertText, deleteText, replaceAllText, updateTextStyle, createImage, createTable, updatePageElementTransform, deleteObject). |
| `render_page_to_image` | read | Render a slide (or notes page) to a PNG and return it as image content, to see its layout and visuals. |
| `list_presentation_comments` | read | List the open comments (and their replies) on a Google Slides presentation. |
| `manage_presentation_comment` | write (destructive) | Create a comment on a Google Slides presentation, reply to one, resolve or reopen it, edit it, or delete a comment or reply. |

### forms (6 tools)

| Tool | Kind | Description |
| --- | --- | --- |
| `create_form` | write | Create a new Google Form with a title (and optional description) and return its ID, edit URL and responder URL. |
| `get_form` | read | Get a Google Form: title, description, URLs, whether it accepts responses, quiz mode, response count, linked spreadsheet, and every item with its item_id, index, type, title, required flag, choices (with correct answers for quizzes), scale bounds or grid rows/columns. |
| `list_form_responses` | read | List a form's responses, newest first, with each answer by question title (and quiz scores). |
| `get_form_response` | read | Get one response to a form by response_id (from list_form_responses). |
| `set_publish_settings` | write (destructive) | Publish or unpublish a form (is_published, for forms using Google's newer publishing model) and open or close it for responses (is_accepting_responses). |
| `batch_update_form` | write (destructive) | Edit a form with Forms API batchUpdate request objects, applied in order (earlier ones stay applied if a later one fails): createItem {item, location:{index}} where item has title, description and one of questionItem.question {required, choiceQuestion {type RADIO\|CHECKBOX\|DROP_DOWN, options [{value}]}, textQuestion {paragraph}, scaleQuestion {low, high, lowLabel, highLabel}, dateQuestion {includeTime, includeYear}, timeQuestion {duration}, grading {pointValue}}, questionGroupItem {grid {columns {type RADIO\|CHECKBOX, options [{value}]}}, questions [{rowQuestion {title}}]}, pageBreakItem {}, textItem {} (section header); updateItem {item {itemId, title, description, questionItem.question {required, choiceQuestion.options}}} or with location {index}; deleteItem {location {index}} or {itemId}; moveItem {originalLocation {index}, newLocation {index}}; updateFormInfo {info {title, description}}; updateSettings {settings {quizSettings {isQuiz}, collectEmail, acceptingResponses, confirmationMessage, limitOneResponsePerUser, shuffleQuestions, progressBar, allowResponseEdits}}. |

### calendar (7 tools)

| Tool | Kind | Description |
| --- | --- | --- |
| `list_calendars` | read | List the calendars in the user's Google Calendar list: calendar_id ("primary" also works for the user's own), name, whether it is the primary calendar, the user's access role, time zone and color. |
| `get_events` | read | List events of a Google Calendar in a time range (recurring events expanded and sorted by start), search them with query, or read one event by event_id. |
| `manage_event` | write (destructive) | Create, update, delete, move or RSVP to a Google Calendar event. |
| `manage_calendar` | write (destructive) | Create, update (name, description, time zone) or delete a secondary Google Calendar; subscribe to or unsubscribe from a calendar in the user's list; and manage sharing: list_sharing shows who has access, share grants a role to a user, group, domain or the public, update_sharing changes a rule's role, unshare removes a rule. |
| `query_freebusy` | read | Get the busy times of one or more calendars (the user's own or other people's, by email, when shared with them) in a time range, and the slots in which none of them is busy. |
| `manage_out_of_office` | write (destructive) | Create, list, update or delete Out of Office events on the user's primary Google Calendar (Workspace accounts). |
| `manage_focus_time` | write (destructive) | Create, list, update or delete Focus Time events on the user's primary Google Calendar (Workspace accounts). |

### tasks (6 tools)

| Tool | Kind | Description |
| --- | --- | --- |
| `list_task_lists` | read | List the user's Google Tasks lists (id, title, updated). |
| `get_task_list` | read | Get one Google Tasks list by ID. |
| `manage_task_list` | write (destructive) | Create, rename (update), delete a Google Tasks list, or clear_completed (hide all completed tasks in it). |
| `list_tasks` | read | List tasks in a Google Tasks list in display order, with subtasks nested under their parent. |
| `get_task` | read | Get one task with its notes, due date, status, parent and links. |
| `manage_task` | write (destructive) | Create, update, delete or move a Google Task. |

### contacts (8 tools)

| Tool | Kind | Description |
| --- | --- | --- |
| `search_contacts` | read | Search people by name, email address or phone number. |
| `get_contact` | read | Get one contact in detail (names, emails, phones, organizations, addresses, birthday, notes, URLs, relations, custom fields, groups). |
| `list_contacts` | read | List the user's saved contacts with names, emails, phones and organizations. |
| `manage_contact` | write (destructive) | Create, update or delete one contact. |
| `list_contact_groups` | read | List contact groups (labels), user-defined and system ones, with member counts. |
| `get_contact_group` | read | Get a contact group with its members' names and email addresses. |
| `manage_contacts_batch` | write (destructive) | Create (contacts: list of contact objects with the same fields as manage_contact), update (updates: list of objects with contact_id plus fields; list fields replace the existing ones) or delete (contact_ids) up to 200 contacts in one request. |
| `manage_contact_group` | write (destructive) | Create a contact group (name), rename it (update), delete it (delete_contacts=true also deletes its contacts), or add/remove members (modify_members with add_contact_ids / remove_contact_ids). |

110 tools in total.
