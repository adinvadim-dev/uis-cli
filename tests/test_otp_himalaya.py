import datetime
import importlib.util
import pathlib
import unittest

PATH = pathlib.Path(__file__).resolve().parents[1] / "tools" / "uis-otp-himalaya.py"
spec = importlib.util.spec_from_file_location("uis_otp_himalaya", PATH)
helper = importlib.util.module_from_spec(spec)
spec.loader.exec_module(helper)

MESSAGE = """Date: Sat, 12 Dec 2026 04:22:42 +0300

Для входа в личный кабинет UIS вам понадобится код:       123456       Никому не сообщайте его!
"""


def at(second):
    return datetime.datetime(2026, 12, 12, 1, 22, second, tzinfo=datetime.timezone.utc)


class FreshCode(unittest.TestCase):
    def test_only_a_message_sent_after_the_login_counts(self):
        self.assertEqual(helper.fresh_code(MESSAGE, at(42)), "123456")
        self.assertIsNone(helper.fresh_code(MESSAGE, at(43)))

    def test_message_without_code_is_ignored(self):
        self.assertIsNone(helper.fresh_code("Date: Sat, 12 Dec 2026 04:22:42 +0300\n\nСчёт 123456", at(0)))


if __name__ == "__main__":
    unittest.main()
