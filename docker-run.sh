#!/bin/sh
# Container entrypoint: generates config and registration on first start, then runs the bridge.

if [ -z "$GID" ]; then
	GID="$UID"
fi

BINARY_NAME=/usr/bin/matrix-max-puppet

if [ ! -f /data/config.yaml ]; then
	$BINARY_NAME -c /data/config.yaml -e
	echo "Didn't find a config file."
	echo "Copied default config file to /data/config.yaml"
	echo "Modify that config file to your liking."
	echo "Start the container again after that to generate the registration file."
	exit
fi

if [ ! -f /data/registration.yaml ]; then
	if ! $BINARY_NAME -g -c /data/config.yaml -r /data/registration.yaml; then
		echo "No registration file yet: first fill in homeserver and appservice in /data/config.yaml."
		exit 1
	fi
	echo "Didn't find a registration file."
	echo "Generated one for you."
	echo "See https://docs.mau.fi/bridges/general/registering-appservices.html on how to use it."
	exit
fi

cd /data
chown -R "$UID:$GID" /data
exec su-exec "$UID:$GID" $BINARY_NAME
