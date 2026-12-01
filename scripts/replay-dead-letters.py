#!/usr/bin/env python3
"""Replay the dead letter queue of the pointer commands of the stack.

It works on stack.dead.letter.drive.pointers only. It takes at most the
messages the queue holds when it starts, and publishes each of them again on
the exchange `drive` with the routing key it first had, read in its x-death
header: the handler of the stack routes by this key (drive.pointer.batch,
drive.sharing.describe), and a message published by the default exchange would
have the name of the queue for key. A message with no readable origin, or that
the exchange does not route, goes back to the dead letter queue.

A message is never lost: the management API acknowledges it when it hands it
over, so it is written in full in the backup file before it is published. If
the publication fails, it is also written in full on the error output, the
following messages are replayed, and the exit code is not 0. The messages of a
backup file are published again with --from-backup.

The exchange `drive` must bind no queue but the one of the stack to these keys:
another consumer would receive the replay.

Only the standard library is used. Usage:

  scripts/replay-dead-letters.py [--dry-run] [--backup FILE] [--api URL] [--vhost V] [QUEUE]
  scripts/replay-dead-letters.py --from-backup FILE [--api URL] [--vhost V]

  --api    management URL (default $RABBITMQ_API or http://localhost:15672)
  --user   (default $RABBITMQ_USER or guest), the password is $RABBITMQ_PASSWORD
  --backup file written before the messages are published
           (default dead-letters-<date and time>.jsonl in the current directory)
"""
import argparse
import base64
import datetime
import json
import os
import sys
import urllib.parse
import urllib.request

QUEUE = "stack.dead.letter.drive.pointers"
EXCHANGE = "drive"
BROKER_HEADERS = ("x-death", "x-first-death", "x-last-death", "x-delivery-count", "x-acquired-count")
ORIGIN_HEADER = "x-replay-origin"


class Api:
    def __init__(self, url, user, password, vhost):
        self.url = url.rstrip("/")
        self.vhost = urllib.parse.quote(vhost, safe="")
        self.auth = "Basic " + base64.b64encode(f"{user}:{password}".encode()).decode()

    def call(self, method, path, body=None):
        data = None if body is None else json.dumps(body).encode()
        req = urllib.request.Request(self.url + path, data=data, method=method)
        req.add_header("Authorization", self.auth)
        req.add_header("Content-Type", "application/json")
        with urllib.request.urlopen(req) as res:
            return json.load(res)

    def get(self, queue, count, remove):
        mode = "ack_requeue_false" if remove else "ack_requeue_true"
        return self.call("POST", f"/api/queues/{self.vhost}/{urllib.parse.quote(queue, safe='')}/get",
                         {"count": count, "ackmode": mode, "encoding": "auto", "truncate": 5000000})

    def queue_size(self, queue):
        # The statistics of the queue are a few seconds old: a peek is exact
        peek = self.get(queue, 1, remove=False)
        return len(peek) + peek[0]["message_count"] if peek else 0

    def publish(self, exchange, routing_key, message):
        name = urllib.parse.quote(exchange or "amq.default", safe="")
        body = {"routing_key": routing_key, "payload": message["payload"],
                "payload_encoding": message["payload_encoding"], "properties": message["properties"]}
        return self.call("POST", f"/api/exchanges/{self.vhost}/{name}/publish", body)["routed"]


def origin_of(message):
    """The routing key the message was first published with, or None."""
    headers = message["properties"].get("headers") or {}
    if isinstance(headers.get(ORIGIN_HEADER), dict):
        return headers[ORIGIN_HEADER]["routing_key"]
    first_queue = headers.get("x-first-death-queue")
    first_exchange = headers.get("x-first-death-exchange")
    for death in headers.get("x-death") or []:
        keys = death.get("routing-keys") or []
        if death.get("queue") == first_queue and death.get("exchange") == first_exchange and keys:
            return keys[0]
    return None


def clean(message):
    """The message as it is published again: without what the broker added."""
    properties = dict(message["properties"])
    properties["headers"] = {k: v for k, v in (properties.get("headers") or {}).items()
                             if not k.startswith(BROKER_HEADERS) and k != ORIGIN_HEADER}
    return {**message, "properties": properties}


def put_back(api, message, key):
    """The message goes back to the dead letter queue, with its origin kept."""
    properties = dict(message["properties"])
    headers = dict(properties.get("headers") or {})
    if key:
        headers[ORIGIN_HEADER] = {"exchange": EXCHANGE, "routing_key": key}
    properties["headers"] = headers
    return api.publish("", QUEUE, {**message, "properties": properties})


def replay_one(api, message):
    """Publish one message again. Returns "replayed" or "kept"; raises on failure."""
    key = origin_of(message)
    if key and api.publish(EXCHANGE, key, clean(message)):
        return "replayed", key
    if not put_back(api, message, key):
        raise RuntimeError("the dead letter queue does not take the message back")
    return "kept", key


def report_failure(message, error):
    print("FAILED (%s), the message is kept in the backup file and here:\n%s"
          % (error, json.dumps(message)), file=sys.stderr)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("queue", nargs="?", default=QUEUE)
    parser.add_argument("--api", default=os.environ.get("RABBITMQ_API", "http://localhost:15672"))
    parser.add_argument("--user", default=os.environ.get("RABBITMQ_USER", "guest"))
    parser.add_argument("--vhost", default="/")
    parser.add_argument("--dry-run", action="store_true")
    parser.add_argument("--backup")
    parser.add_argument("--from-backup")
    args = parser.parse_args()
    if args.queue != QUEUE:
        print(f"only {QUEUE} can be replayed: the handler routes by the key the "
              f"messages had, which {args.queue} does not tell", file=sys.stderr)
        return 2
    api = Api(args.api, args.user, os.environ.get("RABBITMQ_PASSWORD", "guest"), args.vhost)

    failed = replayed = kept = 0
    if args.from_backup:
        with open(args.from_backup) as backup:
            entries = [json.loads(line)["message"] for line in backup if line.strip()]
        print(f"{len(entries)} message(s) in {args.from_backup}")
    else:
        total = api.queue_size(QUEUE)
        print(f"{QUEUE}: {total} message(s) at the start")
        if args.dry_run:
            for message in api.get(QUEUE, total, remove=False) if total else []:
                key = origin_of(message)
                print(f"  would replay on {EXCHANGE} with {key}" if key else "  no readable origin, would stay")
            return 0
        entries = None

    backup = None
    if entries is None:
        path = args.backup or "dead-letters-%s.jsonl" % datetime.datetime.now().strftime("%Y%m%d-%H%M%S")
        backup = open(path, "a")
        print(f"backup: {path}")

    count = len(entries) if entries is not None else total
    for i in range(count):
        if entries is not None:
            message = entries[i]
            if origin_of(message) is None:
                # The run put it back in the queue: it is not published twice
                print("  skipped: no readable origin")
                continue
        else:
            batch = api.get(QUEUE, 1, remove=True)
            if not batch:
                break
            message = batch[0]
            backup.write(json.dumps({"queue": QUEUE, "message": message}) + "\n")
            backup.flush()
            os.fsync(backup.fileno())
        try:
            outcome, key = replay_one(api, message)
        except Exception as error:  # the message is in the backup and on stderr
            report_failure(message, error)
            failed += 1
            continue
        if outcome == "replayed":
            replayed += 1
            print(f"  replayed on {EXCHANGE} with {key}")
        else:
            kept += 1
            print("  kept: " + ("not routed with %s" % key if key else "no readable origin"))
    if backup:
        backup.close()
    print(f"{replayed} replayed, {kept} kept, {failed} failed")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
