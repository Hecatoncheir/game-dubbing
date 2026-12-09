"""По одному зафиксированному результату на содержимое WAV и вид анализа."""
import json
import sqlite3


class AudioAnalysisCache:
    def __init__(self, path):
        self.db = sqlite3.connect(path, timeout=30, isolation_level=None)
        self.db.execute("PRAGMA journal_mode=WAL")
        self.db.execute("""CREATE TABLE IF NOT EXISTS features (
            sha TEXT NOT NULL, kind TEXT NOT NULL, result TEXT NOT NULL,
            PRIMARY KEY (sha, kind)) WITHOUT ROWID""")
        self.hits = self.computed = 0

    def get(self, sha, kind, compute):
        row = self.db.execute("SELECT result FROM features WHERE sha=? AND kind=?",
                              (sha, kind)).fetchone()
        if row is not None:
            try:
                result = json.loads(row[0])
            except (TypeError, ValueError):
                pass
            else:
                self.hits += 1
                return result
        # Вычисление идёт вне транзакции. Исключение оставляет WAV для повторной попытки.
        result = compute()
        self.db.execute("INSERT OR REPLACE INTO features VALUES (?, ?, ?)",
                        (sha, kind, json.dumps(result, separators=(",", ":"), allow_nan=False)))
        self.computed += 1
        return result
