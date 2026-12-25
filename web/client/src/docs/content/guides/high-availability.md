# What stops when

A managed Kubernetes cluster and a managed database each run with one replica or several. This page says what stops with one, what several replicas change, and how to get them.

## In short

| What happens | Kubernetes cluster, one control plane replica | Kubernetes cluster, high availability | Database, one instance | Database, several instances |
|---|---|---|---|---|
| Your operator upgrades the platform, and no machine is replaced | No interruption expected; an open connection to the API is closed once | The same | No interruption expected | The same |
| Your operator upgrades the platform, and its machines are replaced | The API is away while its machine is replaced: 104 seconds and 6 minutes 54 seconds on two sites | The API stays while a replica on another machine answers | Away while its machine is replaced: 75 seconds and 4 minutes 8 seconds on the same two | An instance on another machine takes over |
| A platform machine stops or restarts | The API is away until it runs again | The API stays while a replica on another machine answers | Away until it runs again | An instance on another machine takes over, unless the physical node that runs the platform's own control stopped too: then when that node is back |
| You restart the database or change its size | – | – | A PostgreSQL database was away for 24 seconds in a test | No writes for 4 to 9 seconds in a test, up to 14 with backups; 19 or more where the database does not hand over to another instance yet |
| You apply a platform update or a new Kubernetes version | Requests to the API can fail for some seconds | The same | – | – |

The numbers are single measurements, not a promise. What has no number was not measured. Your operator knows how your location is built: where the whole platform runs on one physical node, a restart of that node stops everything on it, with several replicas too. On a test location of three nodes with one platform machine of each kind, every API and database answered 2 minutes 34 seconds after all nodes were powered on; two node restarts within three minutes kept what ran on them away for 335 seconds. Some locations keep their Kubernetes clusters on a store with one member; there the API of every cluster also stops for seconds to minutes in some platform upgrades, and high availability is not offered. The same holds where all control planes share one platform machine.

When a platform machine is added, replaced or lost, the addresses of clusters and databases can move to another machine. For some seconds connections can then fail, with several replicas too.

When a cluster's API is away your nodes and workloads keep running. You cannot use `kubectl`, and nothing is scheduled or scaled until it is back.

## Turn it on

- **Kubernetes cluster:** press **Turn on high availability** on the cluster's page. The control plane gets three replicas. The console shows the price before and after. It cannot be turned off again, and requests to the API can fail for some seconds while it is applied. When the button is missing the page says why.
- **Database:** press **Scale replicas** on the database's page and choose more instances (not for MariaDB: choose the number when you create the database, or [copy your data into a new one](/docs/guides/databases#mariadb) with more). With the usual price plans you pay for each instance. A PostgreSQL or FerretDB database then hands over to another instance in a planned restart. When its page still shows a **Platform** version below 0.6.2 some minutes later, ask your operator to update it. The instance that runs can be replaced once after the new ones are ready, so your application must reconnect. The dialog says when several instances at your location can stop together.

## What your application should do

- **Reconnect, and keep trying for some minutes.** With several replicas an open connection can still be closed, and a failover takes time: [Databases](/docs/guides/databases) says how long, and what a failover can lose.
- **Look before you repeat a write** whose connection broke without an answer: it may have been taken.
- **Run several copies of your own workload** in a Kubernetes cluster, on more than one node. A highly available control plane does not protect a pod whose node stops.
