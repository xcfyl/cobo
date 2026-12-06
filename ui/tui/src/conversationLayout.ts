type RowRange = {start: number; height: number};

export function conversationLayout(request: {
  rows: number;
  expandedHeaderRows: number;
  wantsWelcome: boolean;
  setupRequired: boolean;
  connectionRows: number;
  approvalRows: number;
  subagentRows: number;
  noticeRows: number;
  unsentRows: number;
  attachmentRows: number;
  menuRows: number;
  composerRows: number;
}) {
  const expandedHeader = request.rows >= 14 && request.expandedHeaderRows > 0 &&
    request.expandedHeaderRows + (request.setupRequired && !request.wantsWelcome ? 2 : 0) +
    request.connectionRows + request.approvalRows + request.subagentRows + request.noticeRows +
    request.unsentRows + request.attachmentRows + request.menuRows + request.composerRows + 1 <= request.rows;
  const welcome = request.wantsWelcome && expandedHeader;

  let remaining = request.rows;
  function reserve(rows: number) {
    const height = Math.min(rows, remaining);
    remaining -= height;
    return height;
  }

  // Keep the input, approval controls and a menu choice available first.
  const input = reserve(Math.min(3, request.composerRows));
  const approvalControls = reserve(Math.min(2, request.approvalRows));
  const menuChoice = reserve(Math.min(1, request.menuRows));
  const footerRows = reserve(1);
  const headerRows = reserve(expandedHeader ? request.expandedHeaderRows : 2);
  const approvalRows = approvalControls + reserve(request.approvalRows - Math.min(2, request.approvalRows));
  const composerRows = input + reserve(request.composerRows - Math.min(3, request.composerRows));
  const menuRows = menuChoice + reserve(request.menuRows - Math.min(1, request.menuRows));
  const setupRows = reserve(request.setupRequired && !welcome ? 2 : 0);
  const connectionRows = reserve(request.connectionRows);
  const noticeRows = reserve(request.noticeRows);
  const attachmentRows = reserve(request.attachmentRows);
  const subagentRows = reserve(request.subagentRows);
  const unsentRows = reserve(request.unsentRows);

  const transcript: RowRange = {start: 1 + headerRows + setupRows + connectionRows, height: remaining};
  const subagents: RowRange = {start: transcript.start + transcript.height + approvalRows, height: subagentRows};
  const menu: RowRange = {
    start: subagents.start + subagents.height + noticeRows + unsentRows + attachmentRows,
    height: menuRows,
  };
  const composer: RowRange = {start: menu.start + menu.height, height: composerRows};
  const dividerRow = !welcome && headerRows >= 2 ? headerRows : undefined;

  return {expandedHeader, welcome, headerRows, dividerRow, setupRows, connectionRows, transcript,
    approvalRows, subagents, noticeRows, unsentRows, attachmentRows, menu, composer, footerRows};
}

export function containsRow(range: RowRange, row: number) {
  return row >= range.start && row < range.start + range.height;
}

export function menuWindowStart(selected: number, visibleRows: number) {
  return Math.max(0, selected - visibleRows + 1);
}
