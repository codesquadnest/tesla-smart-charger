"""Logging setup for the Tesla Smart Charger application."""

import logging
import os
import re
import sys
from collections.abc import Mapping

DEFAULT_LOG_FILE = "tesla-smart-charger.log"

_REDACTIONS = (
    (re.compile(r"(/overload/?\?)[^\s\"']+", re.IGNORECASE), r"\1[redacted]"),
    (
        re.compile(r"('query_string': )b(?:'(?:[^'\\]|\\.)*'|\"(?:[^\"\\]|\\.)*\")"),
        r"\1[redacted]",
    ),
    (re.compile(r"([?&]token=)[^&\s\"']+", re.IGNORECASE), r"\1[redacted]"),
)


def redact(text: str) -> str:
    """
    Remove overload tokens sent as ``?token=`` from *text*.

    That includes the ``query_string`` of an ASGI scope, which uvicorn logs at
    trace level.
    """
    for pattern, replacement in _REDACTIONS:
        text = pattern.sub(replacement, text)
    return text


def _redact_arg(arg: object) -> object:
    """Return *arg*, or its redacted text when that would show a token."""
    if arg is None or isinstance(arg, (int, float)):
        return arg
    text = str(arg)
    redacted = redact(text)
    return arg if redacted == text else redacted


class RedactTokenFilter(logging.Filter):
    """Redact overload tokens from a record's message and arguments."""

    def filter(self, record: logging.LogRecord) -> bool:
        """Rewrite the record in place and always keep it."""
        try:
            self._redact_record(record)
        except Exception:  # noqa: BLE001
            record.msg = "Log record dropped: it could not be checked for tokens"
            record.args = ()
        return True

    def _redact_record(self, record: logging.LogRecord) -> None:
        if isinstance(record.msg, str):
            record.msg = redact(record.msg)
        if isinstance(record.args, Mapping):
            # logging unpacks a single dict argument, so it may be meant for
            # "%s" as a whole or for "%(name)s" fields.
            record.msg = redact(record.getMessage())
            record.args = ()
        elif record.args:
            record.args = tuple(_redact_arg(arg) for arg in record.args)


def redact_server_logs() -> None:
    """
    Redact tokens in uvicorn's logs.

    The filter sits on the loggers, not their handlers, because uvicorn replaces
    the handlers when it starts.
    """
    for name in ("uvicorn.access", "uvicorn.error", "uvicorn.asgi"):
        server_logger = logging.getLogger(name)
        if not any(isinstance(f, RedactTokenFilter) for f in server_logger.filters):
            server_logger.addFilter(RedactTokenFilter())


def get_logger(
    name: str = __name__, *, verbose: bool = False, log_file: str = DEFAULT_LOG_FILE
) -> logging.Logger:
    """
    Set up a logger instance and return it.

    Args:
        name: str - name of the logger
        verbose: bool - whether to log debug messages
        log_file: str - path to the log file

    Returns:
        logger: logging.Logger - the logger instance

    """
    if "TSM_VERBOSE" in os.environ:
        verbose = True

    logger = logging.getLogger(name)

    # logger itself is ensured to be a singleton
    # but handlers should only be added once
    if len(logger.handlers) == 0:
        logger.setLevel(logging.DEBUG if verbose else logging.INFO)
        logger.addFilter(RedactTokenFilter())
        console_handler = logging.StreamHandler(sys.stderr)
        formatter = logging.Formatter(
            "%(asctime)s [%(levelname)s] %(message)s", datefmt="%Y-%m-%d %H:%M:%S %z"
        )
        console_handler.setFormatter(formatter)
        logger.addHandler(console_handler)

        if log_file:
            file_handler = logging.FileHandler(log_file)
            file_handler.setFormatter(formatter)
            logger.addHandler(file_handler)

    return logger
