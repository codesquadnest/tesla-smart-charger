"""Logging setup for the Tesla Smart Charger application."""

import logging
import os
import re
import sys

DEFAULT_LOG_FILE = "tesla-smart-charger.log"

_REDACTIONS = (
    (re.compile(r"(/overload/?\?)[^\s\"']+", re.IGNORECASE), r"\1[redacted]"),
    (re.compile(r"([?&]token=)[^&\s\"']+", re.IGNORECASE), r"\1[redacted]"),
)


def redact(text: str) -> str:
    """Remove overload tokens sent as ``?token=`` from *text*."""
    for pattern, replacement in _REDACTIONS:
        text = pattern.sub(replacement, text)
    return text


class RedactTokenFilter(logging.Filter):
    """Redact overload tokens from a record's message and arguments."""

    def filter(self, record: logging.LogRecord) -> bool:
        """Rewrite the record in place and always keep it."""
        if isinstance(record.msg, str):
            record.msg = redact(record.msg)
        if isinstance(record.args, tuple):
            record.args = tuple(
                redact(arg) if isinstance(arg, str) else arg for arg in record.args
            )
        return True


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
