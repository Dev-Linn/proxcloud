import unittest

from slug import slug


class SlugTest(unittest.TestCase):
    def test_words_are_joined_with_a_hyphen(self):
        self.assertEqual(slug("Two Words"), "two-words")
