#!/bin/sh
# Rebuilds icons.jar. Needs: apt-get install dalvik-exchange libandroid-23-java default-jdk-headless
set -e
cd "$(dirname "$0")"
t=$(mktemp -d)
javac -nowarn -source 8 -target 8 -bootclasspath /usr/lib/android-sdk/platforms/android-23/android.jar -d "$t" Icons.java
(cd "$t" && dalvik-exchange --dex --output=classes.dex *.class)
python3 -I - "$t/classes.dex" icons.jar <<'P'
import sys, zipfile
z = zipfile.ZipFile(sys.argv[2], "w", zipfile.ZIP_DEFLATED)
z.writestr(zipfile.ZipInfo("classes.dex", (2020, 1, 1, 0, 0, 0)), open(sys.argv[1], "rb").read())
P
rm -r "$t"
