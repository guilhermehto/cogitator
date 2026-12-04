use crate::app::{App, SearchKind, Status};
use crate::feed::{abbreviate_home, base_name, Agent, OVERSEER_NAME};
use std::ops::Range;

// Glyphs, colours and widths mirror the TUI's Agents tab (internal/ui) so
// both surfaces read the same.
const GLYPH_ACTIVE: &str = "\u{f0765}";
const GLYPH_INACTIVE: &str = "\u{f0766}";
const GLYPH_STOPPED: &str = "\u{f0667}";
const GLYPH_QUESTION: &str = "\u{f0625}";
const GLYPH_PERMISSION: &str = "\u{f033e}";
const GLYPH_ERROR: &str = "\u{f0026}";
const GLYPH_FINISHED: &str = "\u{f012c}";
const GLYPH_MISSING: &str = "\u{f0e7a}";
const GLYPH_HERE: &str = "▌";
const GLYPH_TAB: &str = "\u{f04e9}";
const GLYPH_BRANCH: &str = "\u{f062c}";
const GLYPH_REPO: &str = "\u{f0ccf}";
const GLYPH_WORKSPACE: &str = "\u{f0cd0}";

const HARNESS_WIDTH: usize = 11;
const DETAIL_MIN_WIDTH: usize = 80;
const BAND_BG: u8 = 237;

const HARNESS_PALETTE: [u8; 22] = [
    33, 39, 45, 51, 75, 81, 99, 105, 111, 117, 135, 141, 147, 153, 165, 171, 177, 183, 203, 207,
    213, 219,
];

const HINTS: [(&str, &str); 3] = [("enter", "jump"), ("r", "refresh"), ("/", "filter")];
const FILTER_HINTS: [(&str, &str); 2] = [("enter", "jump"), ("esc", "clear")];
const FINDER_HINTS: [(&str, &str); 2] = [("enter", "jump"), ("esc", "cancel")];

#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
struct Style {
    fg: Option<u8>,
    bold: bool,
    italic: bool,
    reverse: bool,
}

impl Style {
    const fn fg(colour: u8) -> Self {
        Style {
            fg: Some(colour),
            bold: false,
            italic: false,
            reverse: false,
        }
    }

    const fn bold(self) -> Self {
        Style { bold: true, ..self }
    }

    const fn italic(self) -> Self {
        Style {
            italic: true,
            ..self
        }
    }

    const fn reverse(self) -> Self {
        Style {
            reverse: true,
            ..self
        }
    }
}

const PLAIN: Style = Style {
    fg: None,
    bold: false,
    italic: false,
    reverse: false,
};
const DIM: Style = Style::fg(240);
const HEADER: Style = Style::fg(244).bold();
const RECENT: Style = Style::fg(244).italic();
const REPO: Style = Style::fg(103);
const HINT: Style = Style::fg(214).italic();
const HINT_KEY: Style = Style::fg(111).bold();
const ERROR: Style = Style::fg(196);
const PERMISSION: Style = Style::fg(214).bold();
const QUESTION: Style = Style::fg(226).bold();
const ERRORED: Style = Style::fg(196).bold();
const FINISHED: Style = Style::fg(51).bold();
const INACTIVE: Style = Style::fg(244);
const ACTIVE: Style = Style::fg(82);
const MISSING: Style = Style::fg(196).italic();
const UNKNOWN: Style = Style::fg(226);
const HERE: Style = Style::fg(111);
const CURSOR: Style = PLAIN.reverse();

/// Section titles, indexed by Agent::section, as the TUI's agentSections.
const SECTIONS: [(&str, Style); 4] = [
    ("Needs you", PERMISSION),
    ("Working", ACTIVE.bold()),
    ("Done", FINISHED),
    ("Idle", HEADER),
];

struct Span {
    text: String,
    style: Style,
}

fn span(text: impl Into<String>, style: Style) -> Span {
    Span {
        text: text.into(),
        style,
    }
}

type Line = Vec<Span>;

pub fn render(app: &App, rows: usize, cols: usize, now_unix_secs: i64) -> Vec<String> {
    if rows == 0 {
        return Vec::new();
    }

    let bottom = bottom_lines(app, rows);
    if bottom.is_empty() {
        return render_body(app, rows, cols, now_unix_secs);
    }

    let body_rows = rows - bottom.len();
    let mut lines = render_body(app, body_rows, cols, now_unix_secs);
    lines.resize(body_rows, String::new());
    lines.extend(
        bottom
            .into_iter()
            .map(|line| paint(&truncate(line, cols), None)),
    );
    lines
}

/// The lines pinned under the list: the open search's query, then a notice
/// or, while the list keeps two rows, the key hints. A view too short for
/// all of them keeps the last.
fn bottom_lines(app: &App, rows: usize) -> Vec<Line> {
    let mut bottom = Vec::new();
    if let Some((kind, query)) = app.search() {
        bottom.push(query_line(kind, query));
    }
    match app.notice() {
        Some(notice) => bottom.push(vec![span(notice, HINT)]),
        None if rows > bottom.len() + 2 => bottom.push(footer(app)),
        None => {}
    }

    let overflow = bottom.len().saturating_sub(rows);
    bottom.split_off(overflow)
}

/// The query sits after its prompt with a block cursor, and a placeholder
/// names the search until the user types.
fn query_line(kind: SearchKind, query: &str) -> Line {
    let (prompt, placeholder) = match kind {
        SearchKind::Filter => ("/ ", "filter"),
        SearchKind::Finder => ("❯ ", "go to agent"),
    };

    let mut line = vec![
        span(prompt, HINT_KEY),
        span(query, PLAIN),
        span(" ", CURSOR),
    ];
    if query.is_empty() {
        line.push(span(placeholder, DIM));
    }
    line
}

/// A floating plugin hides on q; a docked sidebar hands focus back to the
/// pane on its right instead, since hiding a docked pane loses its place.
fn footer(app: &App) -> Line {
    match app.search() {
        Some((SearchKind::Filter, _)) => return hint_line(&FILTER_HINTS),
        Some((SearchKind::Finder, _)) => return hint_line(&FINDER_HINTS),
        None => {}
    }

    let dismiss = if app.floating() {
        ("q", "hide")
    } else {
        ("q", "back")
    };
    hint_line(&[&HINTS[..], &[dismiss]].concat())
}

fn hint_line(hints: &[(&str, &str)]) -> Line {
    let mut line = Vec::new();
    for (i, (key, desc)) in hints.iter().enumerate() {
        if i > 0 {
            line.push(span("  ", PLAIN));
        }
        line.push(span(*key, HINT_KEY));
        line.push(span(format!(" {desc}"), DIM));
    }
    line
}

fn render_body(app: &App, rows: usize, cols: usize, now: i64) -> Vec<String> {
    if rows == 0 {
        return Vec::new();
    }

    let status = match app.status() {
        Status::Ready => return render_list(app, rows, cols, now),
        Status::Loading => span("loading…", DIM),
        Status::NotRunning(_) => span("cogitator is not running — start it inside zellij", HINT),
        Status::PermissionDenied => span("permission denied — grant the plugin permissions", HINT),
        Status::Failed(msg) => span(msg.clone(), ERROR),
        Status::Outdated => span(
            "cogitator plugin outdated, run cogitator zellij install",
            HINT,
        ),
    };
    vec![paint(&truncate(vec![status], cols), None)]
}

fn render_list(app: &App, rows: usize, cols: usize, now: i64) -> Vec<String> {
    let agents = app.agents();
    if agents.is_empty() {
        return vec![paint(
            &truncate(vec![span("no agents in flight", DIM)], cols),
            None,
        )];
    }

    let visible = app.visible();
    if visible.is_empty() {
        return vec![paint(&truncate(vec![span("no match", DIM)], cols), None)];
    }

    let selected = app.selected_index();
    let here = app.here_index();
    // The band shows where keys act while the plugin has focus, and where the
    // user is otherwise; App keeps the cursor on that agent while unfocused.
    let band = if app.focused() { selected } else { here };
    let mut lines = Vec::new();
    let (mut selected_line, mut selected_lines) = (0, 0);
    let blocks = match app.search() {
        Some((SearchKind::Finder, _)) => vec![Block {
            title: Some(("Matches", HEADER)),
            rows: &visible,
        }],
        _ => pinned_then_sections(agents, &visible),
    };
    for block in blocks {
        if !lines.is_empty() {
            lines.push(String::new());
        }
        if let Some((title, style)) = block.title {
            let count = format!(" · {}", block.rows.len());
            let header = vec![span(title, style), span(count, DIM)];
            lines.push(paint(&truncate(header, cols), None));
        }
        for &i in block.rows {
            let mark = RowMark {
                band: band == Some(i),
                here: here == Some(i),
            };
            let row = agent_row(&agents[i], mark, cols, now, app.home());
            if selected == Some(i) {
                (selected_line, selected_lines) = (lines.len(), row.len());
            }
            lines.extend(row);
        }
    }

    let selected_rows = selected_line..selected_line + selected_lines;
    let offset = scroll_offset(app.scroll.get(), selected_rows, rows, lines.len());
    app.scroll.set(offset);

    lines.into_iter().skip(offset).take(rows).collect()
}

struct Block<'a> {
    /// The pinned overseer has no title and so no count.
    title: Option<(&'static str, Style)>,
    rows: &'a [usize],
}

/// Puts the visible overseer under no title, then groups the other visible
/// agents into their non-empty sections. App keeps the list in that order,
/// so the overseer and each section are one run.
fn pinned_then_sections<'a>(agents: &[Agent], visible: &'a [usize]) -> Vec<Block<'a>> {
    let pinned_len = visible.partition_point(|&i| agents[i].is_overseer());
    let (pinned, sectioned) = visible.split_at(pinned_len);
    let pinned = Block {
        title: None,
        rows: pinned,
    };

    let sections = SECTIONS.into_iter().enumerate().map(|(section, title)| {
        let start = sectioned.partition_point(|&i| agents[i].section() < section);
        let end = sectioned.partition_point(|&i| agents[i].section() <= section);
        Block {
            title: Some(title),
            rows: &sectioned[start..end],
        }
    });

    std::iter::once(pinned)
        .chain(sections)
        .filter(|block| !block.rows.is_empty())
        .collect()
}

// scroll_offset scrolls no further than it takes to show the selected row,
// which spans selected, whole, or its first line when rows is short.
fn scroll_offset(current: usize, selected: Range<usize>, rows: usize, total: usize) -> usize {
    let mut offset = current.min(total.saturating_sub(rows));
    if selected.start < offset {
        offset = selected.start.saturating_sub(1);
    }
    if selected.end > offset + rows {
        offset = (selected.end - rows).min(selected.start);
    }
    offset
}

struct RowMark {
    band: bool,
    here: bool,
}

// agent_row lays out an agent as the TUI does: status and lead label with
// (when wide enough) harness and age on the right, then the rest of
// row_labels one per line under the lead. A gutter bar marks the agent the
// user is sitting at on every line of its row, whichever row carries the band.
fn agent_row(agent: &Agent, mark: RowMark, cols: usize, now: i64, home: &str) -> Vec<String> {
    let age = agent
        .last_activity_secs()
        .map(|ts| relative_time(now - ts))
        .unwrap_or_default();

    let status = status_cell(agent);
    let indent = " ".repeat(status.text.chars().count());
    let mut labels = row_labels(agent, home).into_iter();
    let mut left = vec![gutter(mark.here), status];
    left.extend(labels.next().unwrap_or_default());
    let mut right = vec![span(age.clone(), DIM)];

    if cols >= DETAIL_MIN_WIDTH {
        let harness = vec![span(agent.harness.clone(), harness_style(&agent.harness))];
        right = pad(truncate(harness, HARNESS_WIDTH), HARNESS_WIDTH);
        right.push(span(format!(" {age:>4}"), DIM));
    }

    let gap = cols.saturating_sub(width(&right) + 2);
    let mut name = pad(truncate(left, gap), gap);
    name.push(span("  ", PLAIN));
    name.extend(right);

    let bg = mark.band.then_some(BAND_BG);
    let mut row = vec![paint(&truncate(name, cols), bg)];
    for label in labels {
        let mut detail = vec![gutter(mark.here), span(indent.clone(), PLAIN)];
        detail.extend(label);
        row.push(paint(&pad(truncate(detail, cols), cols), bg));
    }
    row
}

fn gutter(here: bool) -> Span {
    if here {
        span(GLYPH_HERE, HERE)
    } else {
        span(" ", PLAIN)
    }
}

fn status_cell(agent: &Agent) -> Span {
    let (glyph, style) = match agent.state.as_str() {
        "running" => attention_glyph(&agent.attention),
        "stopped" => (GLYPH_STOPPED, DIM),
        "missing" => (GLYPH_MISSING, MISSING),
        "unknown" => ("?", UNKNOWN),
        _ => ("·", DIM),
    };
    span(format!("{glyph} "), style)
}

fn attention_glyph(attention: &str) -> (&'static str, Style) {
    match attention {
        "permission" => (GLYPH_PERMISSION, PERMISSION),
        "question" => (GLYPH_QUESTION, QUESTION),
        "errored" => (GLYPH_ERROR, ERRORED),
        "finished" => (GLYPH_FINISHED, FINISHED),
        "inactive" => (GLYPH_INACTIVE, INACTIVE),
        _ => (GLYPH_ACTIVE, ACTIVE),
    }
}

// row_labels names an agent one fact per line, as the TUI's agentRowLabels:
// the tab label the user gave it, else what it works on, then the repo or
// workspace it works in.
fn row_labels(agent: &Agent, home: &str) -> Vec<Line> {
    let mut labels = Vec::new();
    if !agent.tab.is_empty() {
        labels.push(vec![span(
            format!("{GLYPH_TAB} {}", agent.tab),
            lead_style(agent),
        )]);
    }
    labels.push(styled_target(agent, home));
    if let Some(place) = styled_place(agent) {
        labels.push(place);
    }
    labels
}

// styled_target names what the agent works on: its branch, else its
// directory.
fn styled_target(agent: &Agent, home: &str) -> Line {
    let lead = lead_style(agent);

    match agent.kind.as_str() {
        _ if agent.is_overseer() => vec![span(OVERSEER_NAME, lead)],
        "stray" => vec![
            span(abbreviate_home(&agent.dir, home), lead),
            span(" ", PLAIN),
            span("stray", RECENT),
        ],
        "workspace" if agent.branch.is_empty() => {
            vec![span(format!("{GLYPH_BRANCH} {}", agent.session_name), lead)]
        }
        _ if agent.branch.is_empty() => vec![span(abbreviate_home(&agent.dir, home), lead)],
        _ => vec![span(format!("{GLYPH_BRANCH} {}", agent.branch), lead)],
    }
}

// styled_place names, muted, the repo the agent's branch lives in, or its
// workspace with the session when that is not named for the branch, and the
// workspace's member repos.
fn styled_place(agent: &Agent) -> Option<Line> {
    let repo = repo_style(agent);

    match agent.kind.as_str() {
        "workspace" => {
            let mut place = format!("{GLYPH_WORKSPACE} {}", agent.workspace);
            if !agent.branch.is_empty() && agent.session_name != agent.branch {
                place.push_str(&format!(" ▸ {}", agent.session_name));
            }
            if !agent.members.is_empty() {
                let names: Vec<String> = agent.members.iter().map(|m| base_name(m)).collect();
                place.push_str(&format!(" · {}", names.join(" ")));
            }
            Some(vec![span(place, repo)])
        }
        "stray" => None,
        _ if agent.branch.is_empty() => None,
        _ => Some(vec![span(
            format!("{GLYPH_REPO} {}", base_name(&agent.repo)),
            repo,
        )]),
    }
}

// lead_style dims a stopped agent's own text.
fn lead_style(agent: &Agent) -> Style {
    if agent.state == "stopped" {
        DIM
    } else {
        PLAIN
    }
}

// repo_style is lead_style for the repo or workspace beside the branch or
// session, which is muted even while the agent runs.
fn repo_style(agent: &Agent) -> Style {
    if agent.state == "stopped" {
        DIM
    } else {
        REPO
    }
}

fn harness_style(harness: &str) -> Style {
    if harness.is_empty() {
        return Style::fg(141).italic();
    }

    let index = fnv1a32(harness) as usize % HARNESS_PALETTE.len();
    Style::fg(HARNESS_PALETTE[index]).italic()
}

fn fnv1a32(s: &str) -> u32 {
    s.bytes().fold(0x811c_9dc5, |hash, byte| {
        (hash ^ u32::from(byte)).wrapping_mul(0x0100_0193)
    })
}

fn width(line: &[Span]) -> usize {
    line.iter().map(|s| s.text.chars().count()).sum()
}

// truncate cuts line to cols display cells, ending in "…" when anything was
// dropped. Cells are counted as chars, which holds for the glyphs used here.
fn truncate(line: Line, cols: usize) -> Line {
    if width(&line) <= cols {
        return line;
    }
    if cols == 0 {
        return Vec::new();
    }

    let mut budget = cols - 1;
    let mut out = Vec::new();
    let mut tail_style = PLAIN;
    for s in line {
        tail_style = s.style;
        let kept: String = s.text.chars().take(budget).collect();
        budget -= kept.chars().count();
        out.push(span(kept, s.style));
        if budget == 0 {
            break;
        }
    }
    out.push(span("…", tail_style));
    out
}

fn pad(mut line: Line, cols: usize) -> Line {
    let missing = cols.saturating_sub(width(&line));
    if missing > 0 {
        line.push(span(" ".repeat(missing), PLAIN));
    }
    line
}

fn paint(line: &[Span], bg: Option<u8>) -> String {
    let mut out = String::new();
    for s in line {
        if s.text.is_empty() {
            continue;
        }

        let codes = sgr_codes(s.style, bg);
        if codes.is_empty() {
            out.push_str(&s.text);
        } else {
            out.push_str(&format!("\x1b[{}m{}\x1b[0m", codes.join(";"), s.text));
        }
    }
    out
}

fn sgr_codes(style: Style, bg: Option<u8>) -> Vec<String> {
    let mut codes = Vec::new();
    if style.bold {
        codes.push("1".to_string());
    }
    if style.italic {
        codes.push("3".to_string());
    }
    if style.reverse {
        codes.push("7".to_string());
    }
    if let Some(fg) = style.fg {
        codes.push(format!("38;5;{fg}"));
    }
    if let Some(bg) = bg {
        codes.push(format!("48;5;{bg}"));
    }
    codes
}

pub fn relative_time(elapsed_secs: i64) -> String {
    if elapsed_secs < 60 {
        return "now".to_string();
    }
    if elapsed_secs < 3600 {
        return format!("{}m", elapsed_secs / 60);
    }
    if elapsed_secs < 48 * 3600 {
        return format!("{}h", elapsed_secs / 3600);
    }
    format!("{}d", elapsed_secs / (24 * 3600))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::app::Key;

    const NOW: i64 = 1_767_225_600;

    fn app_from(json: &str) -> App {
        let mut app = App::new();
        app.apply_list_result(Some(0), json.as_bytes(), b"");
        app
    }

    fn simple_app(ids: &[&str]) -> App {
        app_from(&crate::app::tests::feed_json(ids))
    }

    fn tabbed_app(tabs: &[&str]) -> App {
        let items: Vec<String> = tabs
            .iter()
            .map(|t| format!(r#"{{"id":"/{t}","dir":"/{t}","tab":"{t}"}}"#))
            .collect();
        app_from(&format!(
            r#"{{"version":1,"agents":[{}]}}"#,
            items.join(",")
        ))
    }

    fn one_agent(fields: &str) -> App {
        app_from(&format!(
            r#"{{"version":1,"home":"/Users/me","agents":[{{"id":"/Users/me/p","dir":"/Users/me/p",{fields}}}]}}"#
        ))
    }

    fn plain(line: &str) -> String {
        let mut out = String::new();
        let mut chars = line.chars();
        while let Some(c) = chars.next() {
            if c == '\x1b' {
                for c in chars.by_ref() {
                    if c == 'm' {
                        break;
                    }
                }
                continue;
            }
            out.push(c);
        }
        out
    }

    fn plain_lines(lines: &[String]) -> Vec<String> {
        lines
            .iter()
            .map(|l| plain(l).trim_end().to_string())
            .collect()
    }

    fn row_colours(app: &App, cols: usize) -> String {
        render(app, 5, cols, NOW)[1].clone()
    }

    fn sits_at(app: &mut App, window: &str) {
        app.set_location(crate::app::Location {
            session: "s".into(),
            window: Some(window.into()),
        });
    }

    #[test]
    fn sections_run_needs_you_working_done_then_idle() {
        let app = app_from(
            r#"{"version":1,"agents":[
                {"id":"/x/done","dir":"/x/done","group":"done","ordered_at":"2025-12-31T23:00:00Z"},
                {"id":"/x/ask","dir":"/x/ask","group":"needs_you","ordered_at":"2025-12-31T23:30:00Z"},
                {"id":"/x/stopped","dir":"/x/stopped","group":"stopped","ordered_at":"2025-12-31T21:00:00Z"},
                {"id":"/x/idle","dir":"/x/idle","group":"idle","ordered_at":"2025-12-31T22:00:00Z"},
                {"id":"/x/busy","dir":"/x/busy","group":"working","ordered_at":"2025-12-31T23:10:00Z"}
            ]}"#,
        );
        let lines: Vec<String> = plain_lines(&render(&app, 20, 40, NOW))
            .iter()
            .map(|l| l.split("  ").next().unwrap_or_default().to_string())
            .collect();
        assert_eq!(
            lines[..12],
            [
                "Needs you · 1",
                " · /x/ask",
                "",
                "Working · 1",
                " · /x/busy",
                "",
                "Done · 1",
                " · /x/done",
                "",
                "Idle · 2",
                " · /x/stopped",
                " · /x/idle"
            ]
        );
    }

    fn overseer_app() -> App {
        app_from(crate::app::tests::overseer_feed())
    }

    #[test]
    fn overseer_row_sits_untitled_above_sections_that_do_not_count_it() {
        assert_eq!(
            plain_lines(&render(&overseer_app(), 20, 40, NOW))[..7],
            [
                format!(" {GLYPH_STOPPED} overseer"),
                String::new(),
                "Needs you · 1".into(),
                " · /x/ask".into(),
                String::new(),
                "Idle · 1".into(),
                " · /x/idle".into()
            ]
        );
    }

    #[test]
    fn filter_keeps_a_matching_overseer_above_the_sections() {
        let mut app = overseer_app();
        type_keys(&mut app, "/e");
        assert_eq!(
            plain_lines(&render(&app, 6, 40, NOW)),
            [
                format!(" {GLYPH_STOPPED} overseer"),
                String::new(),
                "Idle · 1".into(),
                " · /x/idle".into(),
                "/ e".into(),
                "enter jump  esc clear".into()
            ]
        );
    }

    #[test]
    fn finder_ranks_the_overseer_among_its_matches() {
        let mut app = overseer_app();
        app.handle_key(Key::Ctrl('p'));
        type_keys(&mut app, "e");
        assert_eq!(
            plain_lines(&render(&app, 5, 40, NOW))[..3],
            [
                "Matches · 2".to_string(),
                " · /x/idle".into(),
                format!(" {GLYPH_STOPPED} overseer")
            ]
        );
    }

    #[test]
    fn rows_leave_the_session_title_out() {
        let app = app_from(
            r#"{"version":1,"agents":[{"id":"/a","dir":"/a"},{"id":"/b","dir":"/b","title":"fix it"}]}"#,
        );
        assert_eq!(
            plain_lines(&render(&app, 5, 40, NOW))[..4],
            ["Idle · 2", " · /a", " · /b", ""]
        );
    }

    #[test]
    fn empty_sections_are_omitted() {
        let app = simple_app(&["/a"]);
        assert_eq!(
            plain_lines(&render(&app, 4, 40, NOW))[..2],
            ["Idle · 1", " · /a"]
        );
    }

    #[test]
    fn worktree_row_puts_the_repo_folder_under_the_branch() {
        let app = one_agent(r#""kind":"worktree","repo":"/Users/me/.dotfiles","branch":"main""#);
        assert_eq!(
            plain_lines(&render(&app, 5, 40, NOW))[1..3],
            [
                format!(" · {GLYPH_BRANCH} main"),
                format!("   {GLYPH_REPO} .dotfiles")
            ]
        );
    }

    fn workspace_lines(fields: &str) -> Vec<String> {
        let app = one_agent(&format!(
            r#""kind":"workspace","workspace":"w","members":["/src/api","/src/web"],{fields}"#
        ));
        plain_lines(&render(&app, 5, 40, NOW))[1..3].to_vec()
    }

    #[test]
    fn workspace_row_puts_the_workspace_and_its_members_under_the_branch() {
        assert_eq!(
            workspace_lines(r#""session_name":"feat","branch":"feat""#),
            [
                format!(" · {GLYPH_BRANCH} feat"),
                format!("   {GLYPH_WORKSPACE} w · api web")
            ]
        );
    }

    #[test]
    fn workspace_row_names_a_session_apart_from_its_branch() {
        assert_eq!(
            workspace_lines(r#""session_name":"checkout","branch":"feat""#)[1],
            format!("   {GLYPH_WORKSPACE} w ▸ checkout · api web")
        );
    }

    #[test]
    fn unbranched_workspace_row_names_the_session_in_place_of_the_branch() {
        assert_eq!(
            workspace_lines(r#""session_name":"s""#)[0],
            format!(" · {GLYPH_BRANCH} s")
        );
    }

    #[test]
    fn stray_row_abbreviates_home_and_tags_stray() {
        let app = one_agent(r#""kind":"stray""#);
        assert_eq!(plain_lines(&render(&app, 5, 40, NOW))[1], " · ~/p stray");
    }

    #[test]
    fn running_agents_show_coloured_attention_glyph() {
        let app = one_agent(r#""kind":"stray","state":"running","attention":"permission""#);
        let row = &row_colours(&app, 40);
        assert!(
            row.contains(&format!("38;5;214m{GLYPH_PERMISSION} ")),
            "{row:?}"
        );

        let app = one_agent(r#""kind":"stray","state":"running","attention":"inactive""#);
        assert!(plain(&render(&app, 5, 40, NOW)[1]).starts_with(&format!(" {GLYPH_INACTIVE}")));
    }

    #[test]
    fn stopped_agents_are_dimmed() {
        let app = one_agent(r#""kind":"worktree","repo":"r","branch":"b","state":"stopped""#);
        let row = &render(&app, 5, 40, NOW)[1..3].join("\n");
        assert!(
            row.contains(&format!("38;5;240m{GLYPH_STOPPED} ")),
            "{row:?}"
        );
        assert!(
            row.contains(&format!("38;5;240m{GLYPH_BRANCH} b")),
            "{row:?}"
        );
        assert!(row.contains(&format!("38;5;240m{GLYPH_REPO} r")), "{row:?}");
    }

    #[test]
    fn running_agents_mute_the_repo() {
        let app = one_agent(r#""kind":"worktree","repo":"r","branch":"b","state":"running""#);
        let row = &render(&app, 5, 40, NOW)[2];
        assert!(row.contains(&format!("38;5;103m{GLYPH_REPO} r")), "{row:?}");
    }

    #[test]
    fn narrow_row_right_aligns_age_at_the_edge() {
        let app = one_agent(
            r#""kind":"worktree","repo":"r","branch":"b","harness":"omp","last_activity":"2025-12-31T23:55:00Z""#,
        );
        let row = plain(&render(&app, 5, 30, NOW)[1]);
        assert_eq!(row.chars().count(), 30);
        assert!(row.ends_with("  5m"), "{row:?}");
        assert!(!row.contains("omp"));
    }

    #[test]
    fn wide_row_adds_harness_column() {
        let app = one_agent(
            r#""kind":"worktree","repo":"r","branch":"b","harness":"omp","last_activity":"2025-12-31T20:00:00Z""#,
        );
        let row = &row_colours(&app, 90);
        assert!(plain(row).ends_with("omp           4h"), "{:?}", plain(row));
        assert!(row.contains("3;38;5;81momp"), "{row:?}");
    }

    #[test]
    fn tab_label_leads_and_the_branch_and_repo_sit_under_it() {
        let app = one_agent(
            r#""kind":"worktree","repo":"r","branch":"b","tab":"LEX-123","title":"fix it","last_activity":"2025-12-31T23:55:00Z""#,
        );
        let lines = plain_lines(&render(&app, 5, 40, NOW));
        assert!(
            lines[1].starts_with(&format!(" · {GLYPH_TAB} LEX-123 ")),
            "{:?}",
            lines[1]
        );
        assert!(lines[1].ends_with(" 5m"), "{:?}", lines[1]);
        assert_eq!(
            lines[2..4],
            [format!("   {GLYPH_BRANCH} b"), format!("   {GLYPH_REPO} r")]
        );
    }

    fn two_tabs_at_second() -> App {
        let mut app = app_from(
            r#"{"version":1,"agents":[{"id":"/a","dir":"/a","tab":"a","window_id":"s:1"},{"id":"/b","dir":"/b","tab":"b","window_id":"s:2"}]}"#,
        );
        sits_at(&mut app, "s:2");
        app
    }

    fn banded(lines: &[String]) -> Vec<usize> {
        (0..lines.len())
            .filter(|&i| lines[i].contains("48;5;237"))
            .collect()
    }

    fn marked_here(lines: &[String]) -> Vec<usize> {
        (0..lines.len())
            .filter(|&i| plain(&lines[i]).starts_with(GLYPH_HERE))
            .collect()
    }

    #[test]
    fn unfocused_band_and_bar_mark_both_lines_of_the_row_the_user_sits_at() {
        let lines = render(&two_tabs_at_second(), 6, 30, NOW);
        assert_eq!(banded(&lines), [3, 4]);
        assert_eq!(marked_here(&lines), [3, 4]);
        for line in &lines[3..5] {
            assert_eq!(plain(line).chars().count(), 30, "{line:?}");
        }
    }

    #[test]
    fn focused_band_follows_the_cursor_and_the_bar_stays_put() {
        let mut app = two_tabs_at_second();
        app.set_focused(true);
        assert_eq!(banded(&render(&app, 6, 30, NOW)), [3, 4]);

        app.handle_key(Key::Up);
        let lines = render(&app, 6, 30, NOW);
        assert_eq!(banded(&lines), [1, 2]);
        assert_eq!(marked_here(&lines), [3, 4]);
    }

    #[test]
    fn unfocused_list_without_an_agent_here_has_no_band() {
        let app = simple_app(&["/a", "/b"]);
        assert!(banded(&render(&app, 6, 30, NOW)).is_empty());
    }

    #[test]
    fn unfocused_list_scrolls_to_the_row_the_user_sits_at() {
        let mut app = app_from(
            r#"{"version":1,"agents":[
                {"id":"/a","dir":"/a","window_id":"s:1"},
                {"id":"/b","dir":"/b","window_id":"s:2"},
                {"id":"/c","dir":"/c","window_id":"s:3"},
                {"id":"/d","dir":"/d","window_id":"s:4"}
            ]}"#,
        );
        sits_at(&mut app, "s:4");
        let lines = plain_lines(&render(&app, 4, 40, NOW));
        assert_eq!(
            lines[..3],
            [
                " · /b".to_string(),
                " · /c".to_string(),
                format!("{GLYPH_HERE}· /d")
            ]
        );
    }

    #[test]
    fn long_names_truncate_with_ellipsis_counting_chars() {
        let app =
            one_agent(r#""kind":"workspace","workspace":"w","session_name":"ñandú日本語日本語""#);
        let row = plain(&render(&app, 5, 16, NOW)[1]);
        assert_eq!(row.chars().count(), 16);
        assert!(
            row.starts_with(&format!(" · {GLYPH_BRANCH} ñandú日本語…")),
            "{row:?}"
        );
    }

    #[test]
    fn footer_offers_back_when_docked_and_hide_when_floating() {
        let mut app = simple_app(&["/a"]);
        let docked = plain_lines(&render(&app, 6, 40, NOW));
        assert_eq!(docked.len(), 6);
        assert_eq!(docked[5], "enter jump  r refresh  / filter  q back");

        app.set_floating(true);
        let floating = plain_lines(&render(&app, 6, 40, NOW));
        assert_eq!(floating[5], "enter jump  r refresh  / filter  q hide");
    }

    fn type_keys(app: &mut App, keys: &str) {
        for c in keys.chars() {
            app.handle_key(Key::Char(c));
        }
    }

    fn sectioned_app() -> App {
        app_from(
            r#"{"version":1,"agents":[
                {"id":"/x/ask","dir":"/x/ask","group":"needs_you"},
                {"id":"/x/busy","dir":"/x/busy","group":"working"},
                {"id":"/x/bask","dir":"/x/bask","group":"idle"}
            ]}"#,
        )
    }

    #[test]
    fn filter_keeps_matching_agents_in_their_sections_above_the_query() {
        let mut app = sectioned_app();
        type_keys(&mut app, "/sk");
        assert_eq!(
            plain_lines(&render(&app, 8, 40, NOW)),
            [
                "Needs you · 1",
                " · /x/ask",
                "",
                "Idle · 1",
                " · /x/bask",
                "",
                "/ sk",
                "enter jump  esc clear"
            ]
        );
    }

    #[test]
    fn empty_filter_shows_a_cursor_and_placeholder() {
        let mut app = sectioned_app();
        app.handle_key(Key::Char('/'));
        let line = &render(&app, 12, 40, NOW)[10];
        assert_eq!(plain(line), "/  filter");
        assert!(line.contains("\x1b[7m \x1b[0m"), "{line:?}");
    }

    #[test]
    fn filter_without_matches_says_no_match() {
        let mut app = sectioned_app();
        type_keys(&mut app, "/zzz");
        assert_eq!(plain_lines(&render(&app, 4, 40, NOW))[0], "no match");
    }

    #[test]
    fn finder_lists_matches_best_first_across_sections() {
        let mut app = app_from(
            r#"{"version":1,"agents":[
                {"id":"/x/fob-bar","dir":"/x/fob-bar","group":"needs_you"},
                {"id":"/x/bar","dir":"/x/bar","group":"idle"}
            ]}"#,
        );
        app.handle_key(Key::Ctrl('p'));
        type_keys(&mut app, "bar");
        assert_eq!(
            plain_lines(&render(&app, 6, 40, NOW)),
            [
                "Matches · 2",
                " · /x/bar",
                " · /x/fob-bar",
                "",
                "❯ bar",
                "enter jump  esc cancel"
            ]
        );
    }

    #[test]
    fn empty_finder_shows_its_placeholder() {
        let mut app = sectioned_app();
        app.handle_key(Key::Ctrl('p'));
        let lines = plain_lines(&render(&app, 8, 40, NOW));
        assert_eq!(lines[6], "❯  go to agent");
    }

    #[test]
    fn one_row_view_keeps_the_query_in_sight() {
        let mut app = sectioned_app();
        type_keys(&mut app, "/sk");
        assert_eq!(plain_lines(&render(&app, 1, 40, NOW)), ["/ sk"]);
    }

    #[test]
    fn scrolling_keeps_the_whole_selected_row_visible() {
        let mut app = tabbed_app(&["a", "b", "c", "d", "e"]);
        for _ in 0..4 {
            app.handle_key(Key::Down);
        }
        let lines = plain_lines(&render(&app, 4, 40, NOW));
        assert_eq!(
            lines[..3],
            [
                "   /d".to_string(),
                format!(" · {GLYPH_TAB} e"),
                "   /e".into()
            ]
        );

        for _ in 0..4 {
            app.handle_key(Key::Up);
        }
        let lines = plain_lines(&render(&app, 4, 40, NOW));
        assert_eq!(
            lines[..3],
            [
                "Idle · 5".to_string(),
                format!(" · {GLYPH_TAB} a"),
                "   /a".into()
            ]
        );
    }

    #[test]
    fn single_line_view_keeps_the_selected_name() {
        let mut app = tabbed_app(&["a", "b", "c"]);
        app.handle_key(Key::Down);
        app.handle_key(Key::Down);
        assert_eq!(
            plain_lines(&render(&app, 1, 40, NOW)),
            [format!(" · {GLYPH_TAB} c")]
        );
    }

    #[test]
    fn never_renders_more_than_rows() {
        let app = simple_app(&["/a", "/b", "/c"]);
        assert_eq!(render(&app, 2, 40, NOW).len(), 2);
        assert!(render(&app, 0, 40, NOW).is_empty());
    }

    #[test]
    fn non_ready_statuses_render_single_line() {
        let mut app = App::new();
        app.apply_list_result(Some(1), b"", b"cogitator is not running");
        assert_eq!(
            plain_lines(&render(&app, 2, 80, NOW)),
            ["cogitator is not running — start it inside zellij"]
        );

        app.set_permission_denied();
        assert_eq!(
            plain_lines(&render(&app, 2, 80, NOW)),
            ["permission denied — grant the plugin permissions"]
        );

        app.apply_list_result(Some(3), b"", b"kaput");
        assert_eq!(plain_lines(&render(&app, 2, 4, NOW)), ["kap…"]);
    }

    #[test]
    fn newer_feed_renders_outdated_message() {
        let app = app_from(&format!(
            r#"{{"version":{},"agents":[{{"id":"/a","dir":"/a"}}]}}"#,
            crate::feed::VERSION + 1
        ));
        assert_eq!(
            plain_lines(&render(&app, 3, 80, NOW))[0],
            "cogitator plugin outdated, run cogitator zellij install"
        );
    }

    #[test]
    fn empty_ready_list_says_no_agents_in_flight() {
        let app = simple_app(&[]);
        assert_eq!(
            plain_lines(&render(&app, 2, 80, NOW)),
            ["no agents in flight"]
        );
    }

    #[test]
    fn notice_replaces_the_footer() {
        let mut app = simple_app(&["/a", "/b", "/c"]);
        app.set_notice("focus failed");
        assert_eq!(
            plain_lines(&render(&app, 4, 40, NOW)),
            ["Idle · 3", " · /a", " · /b", "focus failed"]
        );
        assert_eq!(
            plain_lines(&render(&app, 6, 40, NOW)),
            ["Idle · 3", " · /a", " · /b", " · /c", "", "focus failed"]
        );
    }

    #[test]
    fn notice_alone_fits_a_single_row() {
        let mut app = simple_app(&["/a"]);
        app.set_notice("focus failed");
        assert_eq!(plain_lines(&render(&app, 1, 5, NOW)), ["focu…"]);
    }

    #[test]
    fn relative_time_buckets() {
        assert_eq!(relative_time(-5), "now");
        assert_eq!(relative_time(59), "now");
        assert_eq!(relative_time(300), "5m");
        assert_eq!(relative_time(3 * 3600 + 10), "3h");
        assert_eq!(relative_time(47 * 3600), "47h");
        assert_eq!(relative_time(48 * 3600), "2d");
        assert_eq!(relative_time(361 * 3600), "15d");
    }
}
