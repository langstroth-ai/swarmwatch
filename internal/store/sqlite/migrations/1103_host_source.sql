-- How each run's and turn's host name was decided (internal/hostattr):
-- sender, token or alias. Display only. Rows stored before this version
-- keep '' and read as "from the sender", which is all they could be.
ALTER TABLE runs  ADD COLUMN host_source TEXT NOT NULL DEFAULT '';
ALTER TABLE turns ADD COLUMN host_source TEXT NOT NULL DEFAULT '';
