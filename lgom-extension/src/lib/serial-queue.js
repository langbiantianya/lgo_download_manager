// Serializes async work that reads and writes the same storage key.
//
// Every store in this extension does "read the whole value, change one field,
// write it back". Two of those running at the same time both read the old
// value and the later write silently drops the other one's change — visible as
// a lost log entry on a download burst, or as a config field that stops
// updating. Running them one at a time is enough; the work is a couple of
// storage calls, not a bottleneck.

/**
 * Create a queue: tasks run one at a time, in the order they were submitted.
 *
 * A rejected task does not break the queue — the next one still runs.
 *
 * @returns {<T>(task: () => Promise<T>) => Promise<T>}
 */
export function createSerialQueue() {
	/** @type {Promise<unknown>} */
	let tail = Promise.resolve();

	return (task) => {
		const result = tail.then(task, task);
		tail = result.then(
			() => {},
			() => {}
		);
		return result;
	};
}
