-- guard-task (required task routing) joins the other four gates, tracked and
-- visible the same way. Starts in shadow like every gate must (spec §5.4).
INSERT INTO gates(name, mode) VALUES ('guard-task', 'shadow');
