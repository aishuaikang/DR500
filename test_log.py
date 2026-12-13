import os
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest.mock import patch

os.environ.setdefault("QT_QPA_PLATFORM", "offscreen")

from PyQt5.QtCore import QPoint, QSaveFile
from PyQt5.QtWidgets import QApplication, QFileDialog, QMessageBox

from SignalControlHost import MAX_LOG_ENTRIES, MainWindow


class LogTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.app = QApplication.instance() or QApplication([])

    def setUp(self):
        self.window = MainWindow()
        self.addCleanup(self.window.close)
        self.log = self.window.log_edit
        self.log.clear()

    def test_scrolling_and_rollover(self):
        self.window.show()
        self.app.processEvents()
        bar = self.log.verticalScrollBar()
        for i in range(MAX_LOG_ENTRIES - 1):
            self.window._log("INFO", f"entry {i}\ncontinued")
        self.app.processEvents()
        self.assertGreater(bar.maximum(), 0)
        self.assertEqual(bar.value(), bar.maximum())

        bar.setValue(bar.maximum() // 2)
        first_visible = self.log.cursorForPosition(QPoint(0, 0)).block().text()
        position = bar.value()
        self.window._log("INFO", "full")
        self.assertEqual(bar.value(), position)
        self.window._log("INFO", "latest")
        self.app.processEvents()
        self.assertEqual(first_visible, self.log.cursorForPosition(QPoint(0, 0)).block().text())
        self.assertEqual(self.log.document().blockCount(), MAX_LOG_ENTRIES)
        self.assertIn("entry 1", self.log.document().firstBlock().text())
        self.assertIn("latest", self.log.document().lastBlock().text())

    def save(self, path):
        with (
            patch.object(QFileDialog, "getSaveFileName", return_value=(str(path), "")),
            patch.object(QMessageBox, "warning") as warning,
        ):
            self.window._save_log()
        return warning

    def test_save_and_cancel(self):
        self.window._log("INFO", "中文 <a> & b\ntext")
        with TemporaryDirectory() as directory:
            path = Path(directory) / "0xAB.txt"
            self.save(path).assert_not_called()
            self.assertEqual(path.read_text(encoding="utf-8"), self.log.toPlainText())
            self.assertIn(str(path), self.window.statusBar().currentMessage())
        with patch("SignalControlHost.QSaveFile") as output:
            self.save("").assert_not_called()
            output.assert_not_called()

    def test_save_errors(self):
        write = QSaveFile.write

        def short_write(file, data):
            return write(file, data[:1])

        with TemporaryDirectory() as directory:
            self.save(directory).assert_called_once()
            path = Path(directory) / "existing.txt"
            path.write_bytes(b"old")
            with patch.object(QSaveFile, "write", short_write):
                self.save(path).assert_called_once()
            self.assertEqual(path.read_bytes(), b"old")
            with patch.object(QSaveFile, "commit", return_value=False):
                self.save(path).assert_called_once()
            self.assertEqual(path.read_bytes(), b"old")


if __name__ == "__main__":
    unittest.main()
