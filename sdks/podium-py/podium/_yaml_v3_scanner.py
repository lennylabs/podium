"""The scanner rules of gopkg.in/yaml.v3 where PyYAML's scanner differs.

Spec: §7.6.3 (the client reads each sync.yaml as the MCP server and
``podium sync`` read it), §7.5.2 (defaults.attestation)

PyYAML and yaml.v3 both descend from libyaml, but each changed the scanner in
its own way, so a text one of them refuses can load in the other. ``Scanner``
replaces the PyYAML methods where the two differ with ports of the yaml.v3
functions (gopkg.in/yaml.v3 v3.0.1, scannerc.go), so a sync.yaml loads for
the SDK exactly when it loads for the Go consumers:

- ``need_more_tokens``: yaml.v3 keeps two tokens queued beyond the one the
  parser reads (``yaml_parser_fetch_more_tokens``), for its comment
  handling, so a scanner error up to two tokens past the end of the first
  document refuses the file there. PyYAML stops at the first token past it
  and would read the document.
- ``scan_to_next_token``: yaml.v3 skips a tab between tokens in the flow
  context and where no simple key may start, such as after the ``:`` of a
  block mapping (``yaml_parser_scan_to_next_token``), where PyYAML refuses
  ``policy:\trequire``. A comment on the line of a token is read alone, and
  any other comment with the comment lines after it, over the lines of
  blanks and tabs between them (``yaml_parser_scan_line_comment``,
  ``yaml_parser_scan_comments``).
- ``forward``: a byte order mark inside the stream takes a column.
- ``scan_plain``: yaml.v3 ends a plain scalar at a ``:`` followed by a
  blank or a line break and, in the flow context, at ``,?[]{}``, and it takes
  tabs as white space within and after the scalar
  (``yaml_parser_scan_plain_scalar``). PyYAML also ends it at a ``:``
  followed by a flow indicator, so it reads ``{overlay:}`` as the key
  ``overlay`` where yaml.v3 reads the key ``overlay:``, and it ends the scalar
  at a tab.
- ``scan_directive``: yaml.v3 refuses a directive other than ``%YAML`` and
  ``%TAG``, which PyYAML skips, takes tabs as blanks in a directive, and
  reads a version number of at most two digits (``yaml_parser_scan_directive``).
- ``scan_tag``: a tag ends at a tab as at a space, and a tag with no
  closing ``!`` of its handle, such as ``!~!x``, is a local tag
  (``yaml_parser_scan_tag``).
- ``scan_block_scalar_*``: a tab or a comment may follow the header with no
  blank before it, and a tab where an indentation space can stand refuses
  the file (``yaml_parser_scan_block_scalar``,
  ``yaml_parser_scan_block_scalar_breaks``).
- ``fetch_flow_collection_end``: a ``]`` or ``}`` in the block context
  leaves the flow level at zero (``yaml_parser_decrease_flow_level``).
- ``scan_flow_scalar_non_spaces``: an escape that names a surrogate, such
  as ``\\uD800``, refuses the file (``yaml_parser_scan_flow_scalar``).
- ``stale_possible_simple_keys``, ``fetch_value``: a required simple key
  that went stale refuses the file only where yaml.v3 checks it
  (``yaml_simple_key_is_valid``).

``Parser`` holds the one parser rule that differs: after a ``?`` in a flow
sequence, yaml.v3 consumes a following ``:``, ``,``, or ``]``.
"""

from __future__ import annotations

from yaml.scanner import ScannerError
from yaml.tokens import (
    BlockEntryToken,
    DirectiveToken,
    DocumentEndToken,
    DocumentStartToken,
    ScalarToken,
    StreamEndToken,
    TagToken,
)

_BREAKS = "\r\n\x85\u2028\u2029"
_BLANKZ = "\0 \t" + _BREAKS
_ALPHA = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz-_"
# The tokens after which yaml.v3 reads no comment on the same line.
_NO_LINE_COMMENT = (BlockEntryToken, DirectiveToken, DocumentEndToken, DocumentStartToken, StreamEndToken)
# The bytes yaml.v3 peeks ahead for a comment.
_COMMENT_PEEK = 512
_URI = _ALPHA + ";/?:@&=+$,.!~*'()[]%"


class Parser:
    """A mixin of yaml.v3's parser rules for a PyYAML loader class."""

    def parse_flow_sequence_entry_mapping_key(self):
        # yaml_parser_parse_flow_sequence_entry_mapping_key consumes the
        # token after a "?" in a flow sequence when it is a ":", a ",", or
        # a "]", so "[? ]" and "[? , a]" do not parse in yaml.v3, where
        # PyYAML reads a mapping with an empty key.
        from yaml.tokens import FlowEntryToken, FlowSequenceEndToken, ValueToken

        token = self.get_token()
        if not self.check_token(ValueToken, FlowEntryToken, FlowSequenceEndToken):
            self.states.append(self.parse_flow_sequence_entry_mapping_value)
            return self.parse_flow_node()
        self.get_token()
        self.state = self.parse_flow_sequence_entry_mapping_value
        return self.process_empty_scalar(token.end_mark)


class Scanner:
    """A mixin of yaml.v3's scanner rules for a PyYAML loader class."""

    def need_more_tokens(self):
        if self.done:
            return False
        # Spec: §7.6.3 — the head token and two more, as yaml.v3 queues them.
        if len(self.tokens) < 3:
            return True
        # The head token may begin a simple key, which another token decides;
        # a required key that went stale there refuses the file.
        self.stale_possible_simple_keys()
        for key in self.possible_simple_keys.values():
            if key.token_number == self.tokens_taken:
                self._valid_key(key)
                return True
        return False

    def _stale(self, key) -> bool:
        return key.line != self.line or self.index - key.index > 1024

    def _valid_key(self, key) -> None:
        if self._stale(key):
            self._error("while scanning a simple key", key.mark, "could not find expected ':'")

    def stale_possible_simple_keys(self):
        # yaml.v3 checks a possible simple key only where it matters
        # (yaml_simple_key_is_valid): when the key is the head token, when a
        # ":" follows it, and when another key or indicator replaces it at
        # its flow level (yaml_parser_remove_simple_key). PyYAML refuses a
        # required key here as soon as the scanner leaves its line, also
        # where yaml.v3 never looks at it again, such as past the end of the
        # first document, so a stale required key stays for those checks. A
        # stale key that is not required is dropped, as yaml.v3 reads it as
        # no key.
        for level in list(self.possible_simple_keys):
            key = self.possible_simple_keys[level]
            if not key.required and self._stale(key):
                del self.possible_simple_keys[level]

    def fetch_value(self):
        key = self.possible_simple_keys.get(self.flow_level)
        if key is not None:
            self._valid_key(key)
        return super().fetch_value()

    # The line breaks read since the last character that is no blank, which
    # yaml.v3 keeps as parser.newlines.
    _newlines = 0
    _line_comment = False

    def forward(self, length=1):
        # Reader.forward, with yaml.v3's column: a byte order mark takes a
        # column there, where PyYAML takes none.
        if self.pointer + length + 1 >= len(self.buffer):
            self.update(length + 1)
        for _ in range(length):
            ch = self.buffer[self.pointer]
            self.pointer += 1
            self.index += 1
            if ch in "\n\x85\u2028\u2029" or (ch == "\r" and self.buffer[self.pointer] != "\n"):
                self.line += 1
                self.column = 0
                self._newlines += 1
            else:
                self.column += 1
                if ch not in " \t\r":
                    self._newlines = 0

    def fetch_more_tokens(self):
        super().fetch_more_tokens()
        # yaml.v3 reads a comment on the line of the token it just fetched,
        # past blanks and tabs alike, unless the token is a "-", a document
        # marker, a directive, or the end of the stream, or a line break was
        # read since its last character (yaml_parser_scan_line_comment). Any
        # other comment is read with the comment lines after it.
        last = self.tokens[-1] if self.tokens else None
        self._line_comment = (
            last is not None and not isinstance(last, _NO_LINE_COMMENT) and self._newlines == 0
        )

    def scan_to_next_token(self):
        if self.index == 0 and self.peek() == "\ufeff":
            # yaml.v3's reader strips the mark of the stream, which takes no
            # column.
            self.forward()
            self.column = 0
        if self._line_comment:
            self._line_comment = False
            k = 0
            while k < _COMMENT_PEEK and self.peek(k) in " \t":
                k += 1
            if k < _COMMENT_PEEK and self.peek(k) == "#":
                self.forward(k)
                while self.peek() not in "\0" + _BREAKS:
                    self.forward()
        while True:
            while self.peek() == " " or (self.peek() == "\t" and (self.flow_level or not self.allow_simple_key)):
                self.forward()
            if self.peek() == "#":
                self._scan_comments()
            if not self.scan_line_break():
                return
            if not self.flow_level:
                self.allow_simple_key = True

    def _scan_comments(self):
        """Consume a comment and the comment lines that follow it.

        yaml_parser_scan_comments reads one comment, then looks up to 512
        bytes ahead over blanks, tabs, and line breaks for the next comment,
        and consumes everything up to it, so a line of blanks and tabs that
        lies between two comment lines is never scanned as indentation. It
        stops at the second byte of a U+0085, U+2028, or U+2029 break, which
        is no blank, break, or "#".
        """
        while True:
            while self.peek() not in "\0" + _BREAKS:
                self.forward()
            k = 0
            while k < _COMMENT_PEEK and self.peek(k) in " \t\r\n":
                k += 1
            if k >= _COMMENT_PEEK or self.peek(k) != "#":
                return
            self.forward(k)

    def _error(self, context: str, start_mark, problem: str):
        raise ScannerError(context, start_mark, problem, self.get_mark())

    def _skip_blanks(self) -> None:
        while self.peek() in " \t":
            self.forward()

    def scan_directive(self):
        start_mark = self.get_mark()
        self.forward()
        name = ""
        while self.peek().isascii() and (self.peek().isalnum() or self.peek() in "-_"):
            name += self.peek()
            self.forward()
        if not name:
            self._error("while scanning a directive", start_mark, "could not find expected directive name")
        if self.peek() not in _BLANKZ:
            self._error("while scanning a directive", start_mark, "found unexpected non-alphabetical character")
        if name == "YAML":
            self._skip_blanks()
            major = self._version_number(start_mark)
            if self.peek() != ".":
                self._error("while scanning a %YAML directive", start_mark, "did not find expected digit or '.' character")
            self.forward()
            value = (major, self._version_number(start_mark))
        elif name == "TAG":
            self._skip_blanks()
            handle = self.scan_tag_handle("directive", start_mark)
            if self.peek() not in " \t":
                self._error("while scanning a %TAG directive", start_mark, "did not find expected whitespace")
            self._skip_blanks()
            prefix = self.scan_tag_uri("directive", start_mark)
            if self.peek() not in _BLANKZ:
                self._error("while scanning a %TAG directive", start_mark, "did not find expected whitespace or line break")
            value = (handle, prefix)
        else:
            self._error("while scanning a directive", start_mark, "found unknown directive name")
        end_mark = self.get_mark()
        # The rest of the line: blanks, then a comment, which needs no blank
        # before it here, then a line break.
        self._skip_blanks()
        if self.peek() == "#":
            while self.peek() not in "\0" + _BREAKS:
                self.forward()
        if self.peek() not in "\0" + _BREAKS:
            self._error("while scanning a directive", start_mark, "did not find expected comment or line break")
        self.scan_line_break()
        return DirectiveToken(name, value, start_mark, end_mark)

    def _version_number(self, start_mark) -> int:
        """One number of a %YAML directive, of at most two digits."""
        digits = ""
        while "0" <= self.peek() <= "9":
            digits += self.peek()
            if len(digits) > 2:
                self._error("while scanning a %YAML directive", start_mark, "found extremely long version number")
            self.forward()
        if not digits:
            self._error("while scanning a %YAML directive", start_mark, "did not find expected version number")
        return int(digits)

    def fetch_flow_collection_end(self, TokenClass):
        # yaml.v3 lowers the flow level only above zero
        # (yaml_parser_decrease_flow_level); PyYAML takes a "]" or "}" in the
        # block context to a level of -1, which reads as the flow context.
        if self.flow_level:
            return super().fetch_flow_collection_end(TokenClass)
        self.remove_possible_simple_key()
        self.allow_simple_key = False
        start_mark = self.get_mark()
        self.forward()
        self.tokens.append(TokenClass(start_mark, self.get_mark()))

    def scan_block_scalar_indicators(self, start_mark):
        # The indicators as PyYAML reads them; what may follow them is left to
        # scan_block_scalar_ignored_line, which takes blanks, a tab included,
        # and a comment with no blank before it, as yaml.v3 does.
        chomping = increment = None
        for _ in range(2):
            ch = self.peek()
            if ch in "+-" and chomping is None:
                chomping = ch == "+"
            elif ch in "0123456789" and increment is None:
                if ch == "0":
                    self._error("while scanning a block scalar", start_mark, "found an indentation indicator equal to 0")
                increment = int(ch)
            else:
                break
            self.forward()
        return chomping, increment

    def _no_indentation_tab(self, indent: int | None) -> None:
        # yaml_parser_scan_block_scalar_breaks refuses a tab where an
        # indentation space can stand: anywhere in the indentation before the
        # indentation is known, and below it after.
        if self.peek() == "\t" and (indent is None or self.column < indent):
            self._error("while scanning a block scalar", self.get_mark(), "found a tab character where an indentation space is expected")

    def scan_block_scalar_indentation(self):
        chunks, max_indent, end_mark = super().scan_block_scalar_indentation()
        self._no_indentation_tab(None)
        return chunks, max_indent, end_mark

    def scan_block_scalar_breaks(self, indent):
        chunks = []
        end_mark = self.get_mark()
        while True:
            while self.column < indent and self.peek() == " ":
                self.forward()
            self._no_indentation_tab(indent)
            if self.peek() not in _BREAKS:
                return chunks, end_mark
            chunks.append(self.scan_line_break())
            end_mark = self.get_mark()

    def scan_block_scalar_ignored_line(self, start_mark):
        self._skip_blanks()
        if self.peek() == "#":
            while self.peek() not in "\0" + _BREAKS:
                self.forward()
        if self.peek() not in "\0" + _BREAKS:
            self._error("while scanning a block scalar", start_mark, "did not find expected comment or line break")
        self.scan_line_break()

    def scan_tag(self):
        # yaml_parser_scan_tag: a handle is "!", alphanumerics, and a closing
        # "!"; a tag that has no closing "!" is "!" and a suffix that runs on
        # through every URI character, and a tag ends at a blank, a tab
        # included, or a line break.
        start_mark = self.get_mark()
        if self.peek(1) == "<":
            self.forward(2)
            handle, suffix = None, self.scan_tag_uri("tag", start_mark)
            if self.peek() != ">":
                self._error("while scanning a tag", start_mark, "did not find the expected '>'")
            self.forward()
        else:
            handle = "!"
            self.forward()
            while self.peek() in _ALPHA:
                handle += self.peek()
                self.forward()
            if self.peek() == "!":
                handle += "!"
                self.forward()
            if len(handle) > 1 and handle.endswith("!"):
                suffix = self.scan_tag_uri("tag", start_mark)
            else:
                rest = self.scan_tag_uri("tag", start_mark) if self.peek() in _URI else ""
                handle, suffix = "!", handle[1:] + rest
                if suffix == "":
                    handle, suffix = None, "!"
        if self.peek() not in _BLANKZ:
            self._error("while scanning a tag", start_mark, "did not find expected whitespace or line break")
        return TagToken((handle, suffix), start_mark, self.get_mark())

    def scan_flow_scalar_non_spaces(self, double, start_mark):
        # yaml.v3 refuses an escape that names a surrogate, such as "\uD800"
        # ("found invalid Unicode character escape code"); PyYAML reads it.
        # The decoded stream holds no surrogate, so one in a chunk came from
        # an escape.
        # An escape above U+10FFFF, such as "\U00110000", which yaml.v3 also
        # refuses, makes chr() raise ValueError inside PyYAML.
        try:
            chunks = super().scan_flow_scalar_non_spaces(double, start_mark)
        except ValueError:
            self._error("while parsing a quoted scalar", start_mark, "found invalid Unicode character escape code")
        if any("\ud800" <= c <= "\udfff" for chunk in chunks for c in chunk):
            self._error("while parsing a quoted scalar", start_mark, "found invalid Unicode character escape code")
        return chunks

    def _plain_ends(self) -> bool:
        ch = self.peek()
        return (ch == ":" and self.peek(1) in _BLANKZ) or bool(self.flow_level and ch in ",?[]{}")

    def scan_plain(self):
        chunks: list[str] = []
        start_mark = self.get_mark()
        end_mark = start_mark
        indent = self.indent + 1
        whitespaces = ""
        leading_break = ""
        trailing_breaks: list[str] = []
        leading_blanks = False
        while True:
            if self.column == 0 and self.prefix(3) in ("---", "...") and self.peek(3) in _BLANKZ:
                break
            if self.peek() == "#":
                break
            while self.peek() not in _BLANKZ and not self._plain_ends():
                if leading_blanks:
                    # A line break folds to a space, or to the breaks after it;
                    # U+2028 and U+2029 are kept as they are.
                    if leading_break == "\n":
                        chunks.append("".join(trailing_breaks) if trailing_breaks else " ")
                    else:
                        chunks.append(leading_break + "".join(trailing_breaks))
                    leading_break, trailing_breaks, leading_blanks = "", [], False
                elif whitespaces:
                    chunks.append(whitespaces)
                    whitespaces = ""
                chunks.append(self.peek())
                self.forward()
                end_mark = self.get_mark()
            if self.peek() not in " \t" + _BREAKS:
                break
            while self.peek() in " \t" + _BREAKS:
                if self.peek() in " \t":
                    if leading_blanks and self.column < indent and self.peek() == "\t":
                        raise ScannerError("while scanning a plain scalar", start_mark,
                                           "found a tab character that violates indentation", self.get_mark())
                    if not leading_blanks:
                        whitespaces += self.peek()
                    self.forward()
                elif not leading_blanks:
                    whitespaces = ""
                    leading_break = self.scan_line_break()
                    leading_blanks = True
                else:
                    trailing_breaks.append(self.scan_line_break())
            if not self.flow_level and self.column < indent:
                break
        if leading_blanks:
            self.allow_simple_key = True
        return ScalarToken("".join(chunks), True, start_mark, end_mark)
